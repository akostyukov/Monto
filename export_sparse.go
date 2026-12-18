package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// Short gaps are cheaper to decode continuously. Leave enough material
// on each side for reordered video and the audio packet at a cut.
const (
	minReadGap = 5.0
	readMargin = 0.25
)

func (v mediaStream) needsPreviousGOP() bool {
	return v.Codec == "hevc" || v.BFrames > 0
}

// Starting FFprobe costs more than decoding small gaps in low-resolution
// clips. Budget about 200 full-HD frames per probe, more for pre-roll,
// and two frames for reopening the file at each long gap.
func (p exportPlan) worthSeeking() bool {
	if len(p.parts) < 2 {
		return false
	}
	var removed float64
	var gaps int
	for i, part := range p.parts[1:] {
		if gap := part.from - p.parts[i].to; gap >= minReadGap {
			removed += gap
			gaps++
		}
	}
	v := p.src.video
	threshold := 200.0
	if v.needsPreviousGOP() {
		threshold *= 3
	}
	threshold += 2 * float64(gaps)
	return removed*streamRatio(v.Rate)*float64(v.Width)*float64(v.Height) >= threshold*1920*1080
}

func (t mediaTools) sparseInput(ctx context.Context, p exportPlan) string {
	if len(p.parts) < 2 || p.aviInput() {
		return ""
	}
	v := p.src.video
	switch v.Codec {
	case "h264", "hevc", "av1":
	default:
		return ""
	}
	start, err := strconv.ParseFloat(p.src.startTime, 64)
	grid, ok := p.src.grid()
	if err != nil || start < 0 || !ok || grid.fps < 24 {
		return ""
	}
	for _, track := range p.audio {
		// Sample-count filters require a continuous input. Only skip
		// material when audio uses the same packet clock as the video.
		if track.encoder != streamCopy || track.source.Codec != "aac" {
			return ""
		}
	}
	path, err := filepath.Abs(p.input)
	if err != nil || len(filepath.VolumeName(path)) != 2 || strings.ContainsAny(path, "\r\n\x00") {
		return ""
	}

	var gaps []span
	for i, part := range p.parts[1:] {
		prev := p.parts[i]
		if part.from-prev.to < minReadGap {
			continue
		}
		// A whole-second rounding can skip a nearby keyframe. Seek just
		// before the cut and retain room for AAC priming and B-frames.
		at := math.Floor((part.from-0.1)*1000) / 1000
		// FFprobe and ffconcat seek on the absolute file clock.
		gaps = append(gaps, span{start + prev.to + readMargin, start + at})
	}
	// Probe just one packet per seek. Chunk long interval lists to stay
	// below the Windows command line limit without limiting the cut count.
	var safe []span
	for batch := range slices.Chunk(gaps, 256) {
		if ctx.Err() != nil {
			return ""
		}
		// With an open GOP, pictures may refer to a previous group.
		if v.needsPreviousGOP() {
			batch = t.safeGaps(ctx, path, batch, true)
		}
		safe = append(safe, t.safeGaps(ctx, path, batch, false)...)
	}
	if len(safe) == 0 {
		return ""
	}
	return p.concatList(path, start, safe)
}

// Seeking into a long GOP may land before an already retained frame.
// Leave such gaps in the continuous input to avoid duplicate packets.
func (t mediaTools) safeGaps(ctx context.Context, path string, gaps []span, previous bool) []span {
	if len(gaps) == 0 {
		return nil
	}
	intervals := make([]string, len(gaps))
	for i, gap := range gaps {
		intervals[i] = strconv.FormatFloat(gap.to, 'f', 6, 64) + "%+#1"
	}
	cmd := mediaCommand(ctx, t.probe, "-v", "error", "-select_streams", "V:0",
		"-read_intervals", strings.Join(intervals, ","), "-show_entries", "packet=pts_time,flags",
		"-of", "json", "-i", path)
	var data struct {
		Packets []struct {
			PTS   string `json:"pts_time"`
			Flags string
		}
	}
	out, err := cmd.Output()
	if err != nil || json.Unmarshal(out, &data) != nil || len(data.Packets) != len(gaps) {
		return nil
	}
	safe := gaps[:0]
	for i, gap := range gaps {
		packet := data.Packets[i]
		pts, err := strconv.ParseFloat(packet.PTS, 64)
		if err != nil || !strings.HasPrefix(packet.Flags, "K") || strings.ContainsAny(packet.Flags, "CD") ||
			!(pts > gap.from+readMargin && pts <= gap.to) {
			continue
		}
		if previous {
			gap.to = pts - 0.1
		}
		safe = append(safe, gap)
	}
	return safe
}

func (p exportPlan) concatList(path string, start float64, gaps []span) string {
	var list strings.Builder
	list.WriteString("ffconcat version 1.0\n")
	file := strings.ReplaceAll(filepath.ToSlash(path), "'", "'\\''")
	write := func(from, to float64) {
		fmt.Fprintf(&list, "file 'file:%s'\n", file)
		if from > start { // preserve the first AAC packet, which may have negative PTS
			fmt.Fprintf(&list, "inpoint %.6f\n", from)
		}
		fmt.Fprintf(&list, "outpoint %.6f\n", to)
	}
	from := start + p.joinSeek()
	for _, gap := range gaps {
		write(from, gap.from)
		// Count the skipped time in the virtual input. The original video
		// and audio filters still make every cut on the same timestamps.
		fmt.Fprintf(&list, "duration %.6f\n", gap.to-from)
		from = gap.to
	}
	write(from, start+p.end()+readMargin)
	return list.String()
}

// A missing group in the middle may leave both the stream end and
// duration intact. Check FFmpeg's output frame count before publication.
func (p exportPlan) expectedFrames() int64 {
	if p.inputList == "" {
		return 0
	}
	grid, ok := p.src.grid()
	if !ok {
		return 0
	}
	end := p.duration
	if p.src.video.Duration > 0 {
		end = grid.origin + p.src.video.Duration
	}
	var frames int64
	for _, part := range p.parts {
		frames += max(0, grid.index(min(part.to, end))-grid.index(part.from))
	}
	return frames
}
