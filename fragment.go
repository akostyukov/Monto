package main

import (
	"image"
	"math"

	"gioui.org/layout"
)

type marker uint8

const (
	noMarker marker = iota
	markIn
	markOut
)

// Selection is [from, to), in seconds. Display rounding never feeds back into the cut.
type fragment struct {
	from, to float64
	held     marker
}

func (v *editor) wholeVideo() {
	v.clipRange = fragment{to: v.duration}
	if v.appliedEnd > 0 || v.emptyRange {
		// Changing mpv's end alone won't refill queues drained at the old end.
		v.seekTo(v.shownTime(), !v.paused && !v.ended)
	}
}

func (v *editor) previewBoundary() {
	v.seek.begin(v.shownTime(), v.duration, v.track, v.mouse.X, 0, false)
	v.seek.resume = false
	if !v.paused {
		v.setPaused(true)
	}
}

func (v *editor) setBoundary(which marker, seconds float64) float64 {
	f := &v.clipRange
	// Keep the handles apart by one nominal frame when dragging.
	gap := min(v.duration, 1/max(1, v.fps))
	if v.fps <= 0 {
		gap = min(gap, 0.001)
	}
	if which == markIn {
		f.from = max(0, min(seconds, f.to-gap))
		return f.from
	}
	f.to = min(v.duration, max(seconds, f.from+gap))
	return f.to
}

func (v *editor) timeX(seconds float64) int {
	if v.duration <= 0 {
		return v.track.Min.X
	}
	return v.track.Min.X + int(math.Round(float64(v.track.Dx())*min(1, max(0, seconds/v.duration))))
}

// Include the outer half of the playhead at either end of the track.
func (v *editor) overTrack(gtx layout.Context) bool {
	hit := v.track
	hit.Min.X -= gtx.Dp(8)
	hit.Max.X += gtx.Dp(8)
	hit.Max.Y = v.track.Min.Y + v.track.Dy()/2 + gtx.Dp(12)
	return v.mouse.In(hit)
}

// The playhead and the two brackets occupy separate rows. A short
// selection can be narrower than a pixel; its handles extend outwards.
func (v *editor) markerBox(gtx layout.Context, which marker) image.Rectangle {
	cy := v.track.Min.Y + v.track.Dy()/2
	x, w := v.timeX(v.clipRange.from), gtx.Dp(12)
	if which == markOut {
		x = v.timeX(v.clipRange.to) + w
	}
	return image.Rect(x-w, cy+gtx.Dp(12), x, cy+gtx.Dp(31))
}

func (v *editor) markerAt(gtx layout.Context) marker {
	if !v.canEdit() || v.duration <= 0 {
		return noMarker
	}
	a, b := v.markerBox(gtx, markIn), v.markerBox(gtx, markOut)
	if v.mouse.Y < a.Min.Y || v.mouse.Y >= a.Max.Y+gtx.Dp(3) {
		return noMarker
	}
	x := v.mouse.X
	if x < (a.Max.X+b.Min.X)/2 && x >= a.Min.X-gtx.Dp(4) && x <= a.Max.X+gtx.Dp(6) {
		return markIn
	}
	if x >= b.Min.X-gtx.Dp(6) && x < b.Max.X+gtx.Dp(4) {
		return markOut
	}
	return noMarker
}

// At least four pointer pixels per source pixel or nominal frame. Very
// short clips and magnified video should never speed up when Shift is held.
func fineStep(width int, units float64) int {
	return max(4, int(math.Ceil(float64(width)/max(1, units))))
}

func (v *editor) dragSeconds(dx int) float64 {
	if !v.anchor.fine {
		return float64(dx) * v.duration / float64(max(1, v.track.Dx()))
	}
	fps := v.fps
	if fps <= 0 {
		fps = 1000 // Millisecond steps when the frame rate is unknown.
	}
	return float64(dx/fineStep(v.track.Dx(), v.duration*fps)) / fps
}
