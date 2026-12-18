package main

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Each kept interval is translated to its position on the output clock.
// The FFmpeg filter expressions use a balanced search so neither the
// parser depth nor the work per frame grows linearly with the cut count.
type joinWindow struct {
	start, stop, shift int64 // microseconds relative to the input seek
}

func joinExpr(w []joinWindow, clock string, value func(joinWindow) string) string {
	if len(w) == 1 {
		return value(w[0])
	}
	mid := len(w) / 2
	return fmt.Sprintf("if(lt(%s,%d),%s,%s)", clock, w[mid].start,
		joinExpr(w[:mid], clock, value), joinExpr(w[mid:], clock, value))
}

func (r exportRequest) windows(skip, packet float64) []joinWindow {
	us := func(t float64) int64 { return int64(math.Round(t * 1e6)) }
	var elapsed float64
	out := make([]joinWindow, 0, len(r.parts))
	for _, p := range r.parts {
		gap := p.from - r.start() - elapsed
		if packet > 0 {
			// Remove an integer number of audio packets. Round the
			// cumulative gap, never each edit independently.
			gap = math.Round(gap/packet) * packet
		}
		shift := r.start() - skip + gap
		start := elapsed + shift
		elapsed += p.to - p.from
		out = append(out, joinWindow{us(start), us(elapsed + shift), us(shift)})
	}
	return out
}

func streamRatio(ratio string) float64 {
	a, b, _ := strings.Cut(ratio, "/")
	n, _ := strconv.ParseUint(a, 10, 32)
	d, _ := strconv.ParseUint(b, 10, 32)
	if d == 0 {
		return 0
	}
	return float64(n) / float64(d)
}

type frameGrid struct {
	origin, fps, tick float64
}

func (src mediaInfo) grid() (frameGrid, bool) {
	v := src.video
	fps, tick := streamRatio(v.Rate), streamRatio(v.TimeBase)
	origin, ok := src.trackStart(v)
	if !ok || v.Rate != v.BaseRate || fps <= 0 || tick <= 0 || tick*fps > 1 {
		return frameGrid{}, false
	}
	return frameGrid{origin, fps, tick}, true
}

// Index of the first frame at or after t on the source timestamp grid.
func (g frameGrid) index(t float64) int64 {
	if t <= g.origin {
		return 0
	}
	n := math.Round((t - g.origin) * g.fps)
	pts := g.origin + math.Round(n/(g.tick*g.fps))*g.tick
	if math.Round(pts*1e6) < math.Round(t*1e6) {
		n++
	}
	return int64(n)
}

// For CFR an edit between frames removes a whole number of frames. Measure
// just the internal gaps on that grid, taking source timestamp rounding and
// the video track's initial offset into account. Preserve the outer limits,
// the original timestamps inside each piece and the exact cuts for VFR.
func (r exportRequest) joinClock(src mediaInfo) exportRequest {
	grid, ok := src.grid()
	if !ok {
		return r
	}
	nextFrame := func(t float64) float64 {
		if t < grid.origin {
			return t
		}
		return grid.origin + float64(grid.index(t))/grid.fps
	}
	parts := make([]span, len(r.parts))
	for i, p := range r.parts {
		if i > 0 {
			p.from = nextFrame(p.from)
		}
		if i+1 < len(parts) {
			p.to = nextFrame(p.to)
		}
		if p.from >= p.to {
			return r
		}
		parts[i] = p
	}
	r.parts = parts
	return r
}

func (r exportRequest) joinVideo(s mediaStream, skip float64, clock exportRequest) string {
	var prefix string
	if r.aviInput() {
		// In AVI the decoder assigns presentation times from DTS. Subtract
		// its delay and account for seeking on whole video ticks.
		if tick := streamRatio(s.TimeBase); tick > 0 {
			skip = math.Round(skip/tick) * tick
		}
		if s.BFrames > 0 {
			prefix = fmt.Sprintf("setpts=PTS-%d,", s.BFrames)
		}
	}
	w := r.windows(skip, 0)
	for i, p := range clock.windows(skip, 0) {
		w[i].shift = p.shift
	}
	selectFrames := joinExpr(w, "pts", func(p joinWindow) string {
		return fmt.Sprintf("between(pts,%d,%d)", p.start, p.stop-1)
	})
	filter := prefix + "settb=AVTB,select='" + selectFrames + "'"
	if r.aviInput() && s.Rate == s.BaseRate && streamRatio(s.Rate) > 0 {
		// AVI counts time in whole frames. A fractional initial delay can
		// create an empty frame or round two timestamps to the same tick.
		filter += ",setpts=N/(" + s.Rate + ")/TB"
	} else {
		shift := joinExpr(w, "PTS", func(p joinWindow) string { return strconv.FormatInt(p.shift, 10) })
		filter += ",setpts='PTS-" + shift + "'"
	}
	if r.cropped() {
		filter += "," + r.cropFilters(s)
	}
	return filter
}

// In Matroska a packet exactly on a cut can be rounded down by a
// fraction of a millisecond on one side and up on the other. Compare
// halfway between packet timestamps on both sides of each interior cut.
// Keep the original shifts, packet bytes and outer trim points intact.
func alignPacketCuts(w []joinWindow, origin, packet float64) {
	for i := 1; i < len(w); i++ {
		stop := w[i-1].stop
		// The windows have already been rounded to whole microseconds.
		n := math.Ceil(((float64(stop)-0.5)/1e6 - origin) / packet)
		between := int64(math.Round((origin + (n-0.5)*packet) * 1e6))
		w[i-1].stop = between
		w[i].start += between - stop
	}
}

func (r exportRequest) joinAudio(s mediaStream, skip, start float64) string {
	var packet float64
	if rate, err := strconv.Atoi(s.SampleRate); err == nil && rate > 0 {
		switch s.Codec {
		case "aac":
			packet = 1024 / float64(rate)
		case "mp3":
			packet = 1152 / float64(rate)
			if rate < 32000 {
				packet /= 2
			}
		case "ac3":
			packet = 1536 / float64(rate)
		default:
			// Block-based audio in AVI can use one tick per block.
			if tick := streamRatio(s.TimeBase); r.aviInput() && tick*float64(rate) > 1 {
				packet = tick
			}
		}
	}
	w := r.windows(skip, packet)
	if s.TimeBase == "1/1000" && packet > 0 && strings.EqualFold(filepath.Ext(r.input), ".mkv") {
		alignPacketCuts(w, start-skip, packet)
	}
	if strings.EqualFold(filepath.Ext(r.output), ".avi") && packet > 0 {
		// AVI cannot represent negative audio preroll. Choose whole packets
		// by their centres and start at zero to avoid padding the video.
		const centre = "round((pts+duration/2)*tb*1000000)"
		drop := joinExpr(w, centre, func(p joinWindow) string {
			return fmt.Sprintf("lt(%s,%d)+gte(%s,%d)", centre, p.start, centre, p.stop)
		})
		if spanDuration(r.parts) < packet {
			// A single video frame can be shorter than one audio packet.
			drop = fmt.Sprintf("lte(round((pts+duration)*tb*1000000),%d)+gt(round(pts*tb*1000000),%d)", w[0].start, w[0].start)
		}
		return "noise=amount=0:drop='" + drop + "',setts=ts=N*DURATION"
	}
	drop := joinExpr(w, "round(pts*tb*1000000)", func(p joinWindow) string {
		before := fmt.Sprintf("lt(round(pts*tb*1000000),%d)", p.start)
		if p.start == w[0].start {
			// Only the first cut needs the overlapping packet for priming.
			before = fmt.Sprintf("lt(round((pts+duration)*tb*1000000),%d)", p.start)
		}
		return fmt.Sprintf("%s+gte(round(pts*tb*1000000),%d)", before, p.stop)
	})
	shift := joinExpr(w, "round(PTS*TB*1000000)", func(p joinWindow) string { return strconv.FormatInt(p.shift, 10) })
	end := strconv.FormatFloat(spanDuration(r.parts), 'f', 6, 64)
	filter := "noise=amount=0:drop='" + drop + "',"
	if r.aviInput() && packet > 0 {
		// In MP4 describe the overlap at a cut in samples, even if the
		// source AVI audio clock only had one tick per packet.
		filter += "setts=time_base=1/" + s.SampleRate + ":prescale=1,"
	}
	return filter + "setts=ts='TS-round((" + shift + ")/(1000000*TB))'," +
		"setts=duration='min(DURATION,round(" + end + "/TB)-PTS)'"
}

// Split decoded audio at sample boundaries in one pass. Discard gaps
// before concatenation so a long cut never buffers the entire recording.
func (r exportRequest) joinSamples(s mediaStream, skip float64) (string, error) {
	rate, err := strconv.Atoi(s.SampleRate)
	if err != nil || rate <= 0 {
		return "", fmt.Errorf("Не удалось определить частоту аудиодорожки")
	}
	samples := func(t float64) int64 { return int64(math.Round(t * float64(rate))) }
	// Round the cumulative duration, not each individual piece. For
	// example, one frame at 180 FPS spans 266⅔ samples at 48 kHz.
	var elapsed float64
	var removed int64
	var cuts, outputs, gaps, kept strings.Builder
	for i, part := range r.parts {
		if i > 0 {
			if i > 1 {
				cuts.WriteByte('|')
			}
			stop := samples(elapsed) + removed
			removed = samples(part.from - r.start() - elapsed)
			fmt.Fprintf(&cuts, "%d|%d", stop, samples(elapsed)+removed)
			fmt.Fprintf(&outputs, "[gap%d]", i)
			fmt.Fprintf(&gaps, "[gap%d]anullsink;", i)
		}
		fmt.Fprintf(&outputs, "[part%d]", i)
		fmt.Fprintf(&kept, "[part%d]", i)
		elapsed += part.to - part.from
	}
	start := samples(r.start() - skip)
	// Honour any initial delay before splitting by sample count.
	trim := fmt.Sprintf("aresample=first_pts=0,atrim=start_pts=%d:end_pts=%d,asetpts=PTS-STARTPTS", start, start+removed+samples(elapsed))
	if len(r.parts) == 1 {
		return trim, nil
	}
	return fmt.Sprintf("%s,asegment=samples=%s%s;%s%sconcat=n=%d:v=0:a=1,asetpts=N/SR/TB",
		trim, cuts.String(), outputs.String(), gaps.String(), kept.String(), len(r.parts)), nil
}

func (r exportRequest) joinSeek() float64 {
	// Subtract a whole second from both tracks, leaving room for priming.
	return math.Max(0, math.Floor(r.start()-0.05))
}

func (r exportPlan) joinArguments(dir string) ([]string, error) {
	skip := r.joinSeek()
	clock := r.joinClock(r.src)
	var args []string
	if r.inputList != "" {
		list := filepath.Join(dir, "input.ffconcat")
		if err := os.WriteFile(list, []byte(r.inputList), 0600); err != nil {
			return nil, err
		}
		// Only the generated local list may use absolute file names.
		args = append(args, "-copyts", "-f", "concat", "-protocol_whitelist", "file", "-safe", "0", "-i", list)
	} else {
		if skip > 0 {
			args = append(args, "-ss", strconv.FormatFloat(skip, 'f', 0, 64))
		}
		args = append(args, "-t", strconv.FormatFloat(r.end()-skip+readMargin, 'f', 6, 64), "-i", r.input)
	}
	args = append(args, "-map", "0:V:0")
	// Read option values from private files to bypass the Windows command
	// line length limit even with thousands of intervals.
	video := filepath.Join(dir, "video.txt")
	if err := os.WriteFile(video, []byte(r.joinVideo(r.src.video, skip, clock)), 0600); err != nil {
		return nil, err
	}
	args = append(args, "-/filter:v", video)
	args = append(args, r.encodeVideo()...)
	args = append(args, r.audioArgs()...)
	for i, track := range r.audio {
		audio := filepath.Join(dir, fmt.Sprintf("audio%d.txt", i))
		var opt, filter string
		if track.encoder == streamCopy {
			start, _ := r.src.trackStart(track.source)
			opt, filter = "-/bsf:a:", clock.joinAudio(track.source, skip, start)
		} else {
			opt = "-/filter:a:"
			var err error
			filter, err = clock.joinSamples(track.source, skip)
			if err != nil {
				return nil, err
			}
		}
		if err := os.WriteFile(audio, []byte(filter), 0600); err != nil {
			return nil, err
		}
		args = append(args, opt+strconv.Itoa(i), audio)
	}
	return args, nil
}
