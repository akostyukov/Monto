package main

import (
	"image"
	"math"
	"strconv"
	"time"
)

// Floating-point slack in seconds, well below a timestamp tick in OBS.
const ptsEpsilon = 1e-8

// Keep the thumb attached to the pointer while mpv is moving between frames.
// Only the latest target matters. An earlier preview must never move it back.
type seekControl struct {
	dragging, settling, resume bool
	inFlight, running          bool
	exact, dirty               bool
	boundary                   bool
	queuedStep                 int // -1 or +1 while a precise seek is still landing
	offset                     float64
	target, landed             float64
	changed, sent, deadline    time.Time
}

func (s *seekControl) active() bool { return s.dragging || s.settling }

func (p *player) rangeEnd() float64 {
	if p.clipRange.to > 0 {
		return p.clipRange.to
	}
	return p.duration
}

func (p *player) clampTime(t float64) float64 {
	return min(p.rangeEnd(), max(p.clipRange.from, t))
}

func (p *player) frameTolerance() float64 {
	// MKV timestamps may be rounded to milliseconds.
	if p.fps <= 0 {
		return 1.0 / 24
	}
	return 1/p.fps + 0.001
}

func (p *player) shownTime() float64 {
	if p.seek.active() {
		return p.seek.target
	}
	return p.clampTime(p.position)
}

// Only the transport clock is relative. The playhead, markers and export
// continue to use timestamps in the original recording.
func (p *player) fragmentTime() (elapsed, total float64) {
	start := p.clipRange.from
	total = max(0, p.rangeEnd()-start)
	if !p.seek.active() {
		// The first and last decoded frames can be just inside the cuts.
		if p.atOut || p.ended {
			return total, total
		}
		if p.seek.target == start && p.position == p.seek.landed {
			return 0, total
		}
	}
	return min(total, max(0, p.shownTime()-start)), total
}

func (s *seekControl) begin(pos, duration float64, track image.Rectangle, x, radius int, resume bool) {
	if !s.active() {
		s.resume = resume
	}
	s.dragging, s.settling = true, false
	s.boundary = false
	s.queuedStep = 0
	s.sent = time.Time{}
	s.dirty, s.exact = true, false
	s.offset = 0
	knob := float64(track.Min.X) + float64(track.Dx())*pos/duration
	if dist := float64(x) - knob; math.Abs(dist) <= float64(radius) {
		s.offset = dist
	}
}

func (p *player) movePlayhead(x int, track image.Rectangle, now time.Time) {
	t := (float64(x-track.Min.X) - p.seek.offset) / float64(max(1, track.Dx()))
	p.seek.aim(p.clampTime(t*p.duration), now)
}

func (s *seekControl) aim(next float64, now time.Time) {
	if next != s.target || s.sent.IsZero() {
		s.target, s.changed = next, now
		s.dirty, s.exact = true, false
	}
}

func (s *seekControl) release(now time.Time) {
	s.dragging, s.settling = false, true
	s.deadline = now.Add(3 * time.Second)
}

func (p *player) seekTo(t float64, resume bool) {
	if !p.paused {
		p.setPaused(true)
	}
	now := time.Now()
	p.seek.queuedStep = 0
	p.seek.resume = resume
	p.seek.sent = time.Time{}
	p.seek.aim(p.clampTime(t), now)
	p.seek.release(now)
}

// Limit playback in the decoder. A 30 Hz UI poll can miss several frames
// at OBS rates. A seek after changing the end also flushes buffered audio.
func (p *player) applyEnd() bool {
	end := p.rangeEnd()
	if end >= p.duration {
		end = 0
	}
	if p.appliedEnd == end {
		return true
	}
	value := "none"
	if end > 0 {
		// Exclude a frame exactly at the out point despite PTS roundoff.
		value = strconv.FormatFloat(end-ptsEpsilon, 'f', 9, 64)
	}
	if err := p.client.SetPropertyString("file-local-options/end", value); err != nil {
		p.reportIssue("Конец фрагмента: " + err.Error())
		return false
	}
	p.appliedEnd = end
	return true
}

// mpv accepts a frame up to 5 ms before an exact seek target. Compensate
// at the in point. At the out point the native end selects the last frame
// before the cut, even with irregular frame timestamps.
func (p *player) seekTime(target float64) float64 {
	const tolerance = 0.005 - ptsEpsilon
	if p.joined || target >= p.rangeEnd() && p.rangeEnd() < p.duration {
		return target + tolerance
	}
	if p.clipRange.from > 0 {
		return max(target, p.clipRange.from+tolerance)
	}
	return target
}

func (p *player) seekLanded() bool {
	if p.position < p.clipRange.from-ptsEpsilon || p.rangeEnd() < p.duration && p.position >= p.rangeEnd() {
		return false
	}
	tolerance := max(0.005, p.frameTolerance())
	return math.Abs(p.position-p.seek.target) <= tolerance ||
		p.ended && p.seek.target >= p.rangeEnd()-tolerance
}

func (p *player) processSeek(now time.Time) {
	s := &p.seek
	if !p.ready || p.reloading || p.duration <= 0 {
		return
	}
	if !s.active() {
		if p.emptyRange {
			s.queuedStep = 0
			return
		}
		if s.queuedStep != 0 && !s.running {
			p.step(s.queuedStep > 0)
			return
		}
		// Back-stepping in a variable-frame-rate recording can jump farther
		// than a nominal frame. Recover before allowing playback to resume.
		if !s.running && p.position < p.clipRange.from-ptsEpsilon {
			p.seekTo(p.clipRange.from, false)
		} else if !s.running && p.rangeEnd() < p.duration && !p.atOut &&
			(p.position >= p.rangeEnd() || p.ended && p.paused) {
			// At EOF the clock may follow the last audio sample. Park on the
			// actual final video frame so a back-step moves exactly once.
			p.seekTo(p.rangeEnd(), false)
		} else {
			return
		}
	}
	if s.settling && now.After(s.deadline) {
		s.resume = false
		p.finishSeek()
		return
	}
	if s.inFlight {
		return
	}
	if s.exact {
		// CommandReply means accepted, not displayed. Ignore stale positions.
		if s.settling && !s.running {
			// A restart from the previous segment can arrive during an EDL
			// seek. Its provisional time-pos is not a displayed frame.
			if !p.decodedPosition() {
				return
			}
			// With end enforced, mpv falls back to the preceding frame if
			// the selection lies entirely between video timestamps.
			p.emptyRange = p.position < p.clipRange.from-ptsEpsilon
			if p.emptyRange || p.seekLanded() {
				p.finishSeek()
			}
		}
		return
	}
	exact := s.boundary || s.settling || p.joined || p.clipRange.from > 0 || p.rangeEnd() < p.duration ||
		now.Sub(s.changed) >= 100*time.Millisecond
	// Markers move every frame. Coalesce decoder requests during a drag,
	// but always seek to the final timestamp immediately on release.
	if s.dragging && now.Sub(s.sent) < 50*time.Millisecond {
		return
	}
	mode := "absolute+keyframes"
	if exact {
		mode = "absolute+exact"
	} else if !s.dirty {
		return
	}
	if !p.applyEnd() {
		s.resume = false
		p.finishSeek()
		return
	}
	seconds := strconv.FormatFloat(p.seekTime(s.target), 'f', 9, 64)
	if err := p.client.CommandAsync(seekReply, []string{"seek", seconds, mode}); err != nil {
		p.reportIssue("Перемотка: " + err.Error())
		s.resume = false
		p.finishSeek()
		return
	}
	s.inFlight, s.running = true, true
	s.dirty, s.exact, s.sent = false, exact, now
}

func (p *player) finishSeek() {
	p.seek.landed = p.position
	p.atOut = p.seek.target >= p.rangeEnd()
	resume := p.seek.resume && p.ready && !p.ended && !p.atOut && !p.emptyRange
	p.seek.dragging, p.seek.settling, p.seek.resume = false, false, false
	if resume {
		p.setPaused(false)
	}
}
