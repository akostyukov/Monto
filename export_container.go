package main

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

var inputFormats = []string{".mp4", ".mkv", ".mov", ".avi"}

const inputFormatLabel = "MP4, MKV, MOV или AVI"

func supportedContainer(ext string) bool {
	return slices.Contains(inputFormats, strings.ToLower(ext))
}

// The first entry is the default in the save dialog. Use the same list
// when validating an export, even if it didn't come from the dialog.
func exportFormats(input string) []string {
	ext := strings.ToLower(filepath.Ext(input))
	if !supportedContainer(ext) {
		return nil
	}
	if ext == ".mp4" {
		return []string{ext}
	}
	return []string{ext, ".mp4"}
}

const streamCopy = "copy"

type audioPlan struct {
	source  mediaStream
	encoder string // FFmpeg -c:a accepts copy, the source PCM codec or AAC
}

func (a audioPlan) outputCodec() string {
	if a.encoder == streamCopy {
		return a.source.Codec
	}
	return a.encoder
}

type exportPlan struct {
	exportRequest
	src       mediaInfo
	copyVideo bool
	inputList string      // optional local ffconcat input for widely separated intervals
	audio     []audioPlan // one decision per track, in source order
}

func (r exportRequest) aviInput() bool {
	return strings.EqualFold(filepath.Ext(r.input), ".avi")
}

func (t mediaTools) planExport(ctx context.Context, r exportRequest, src mediaInfo) (exportPlan, error) {
	trimmed := r.trimmed()
	changeContainer := !strings.EqualFold(filepath.Ext(r.input), filepath.Ext(r.output))
	p := exportPlan{exportRequest: r, src: src, copyVideo: !trimmed && !r.cropped()}
	// AVI with B-frames has only a decode clock. Let the decoder
	// restore presentation order before writing MP4.
	if changeContainer && r.aviInput() && src.video.BFrames > 0 {
		p.copyVideo = false
	}
	if changeContainer && p.copyVideo {
		var err error
		p.copyVideo, err = t.canRemux(ctx, r, "0:V:0", src.video.Codec)
		if err != nil {
			return p, err
		}
	}
	tracks := src.audio
	if r.mute {
		tracks = nil
	}
	for i, s := range tracks {
		encoder := streamCopy
		// A PCM packet can span both sides of a cut. Repack the selected
		// samples in the identical PCM format, without lossy compression.
		if trimmed && (strings.HasPrefix(s.Codec, "pcm_s") ||
			strings.HasPrefix(s.Codec, "pcm_u") || strings.HasPrefix(s.Codec, "pcm_f")) {
			encoder = s.Codec
		}
		if changeContainer {
			ok, err := t.canRemux(ctx, r, "0:a:"+strconv.Itoa(i), s.Codec)
			if err != nil {
				return p, err
			}
			if !ok {
				encoder = "aac"
			}
		}
		p.audio = append(p.audio, audioPlan{source: s, encoder: encoder})
	}
	if p.worthSeeking() {
		p.inputList = t.sparseInput(ctx, p)
	}
	return p, ctx.Err()
}

// Common OBS streams need no extra process. For other codecs ask the
// installed FFmpeg muxer to write one packet to a discarded stream.
func (t mediaTools) canRemux(ctx context.Context, r exportRequest, stream, codec string) (bool, error) {
	switch codec {
	case "h264", "hevc", "av1", "vp9", "aac", "mp3", "ac3", "eac3", "opus", "flac", "alac":
		return true, nil
	}
	args := []string{"-v", "error", "-nostdin", "-i", r.input, "-map", stream, "-c", "copy", "-frames", "1"}
	// MP4 is the only destination when changing containers.
	args = append(args, "-f", "mp4", "-movflags", "+frag_keyframe+delay_moov")
	err := mediaCommand(ctx, t.ffmpeg, append(args, "pipe:1")...).Run()
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return false, nil
	}
	return err == nil, err
}

func (p exportPlan) audioArgs() []string {
	if len(p.audio) == 0 {
		return []string{"-an"}
	}
	args := []string{"-map", "0:a?"}
	for i, a := range p.audio {
		idx := strconv.Itoa(i)
		args = append(args, "-c:a:"+idx, a.encoder)
		if a.encoder == "aac" {
			kbps := min(512, 128*max(1, a.source.Channels))
			args = append(args, "-b:a:"+idx, fmt.Sprintf("%dk", kbps))
		}
	}
	return args
}

// Matroska stores OBS timestamps in milliseconds. Round relative to the
// first picture, preserving its A/V offset. Rounding absolute timestamps
// to 1/fps can collapse two DTS values at a cut between frames.
func (p exportPlan) videoTiming() []string {
	v := p.src.video
	if !strings.EqualFold(filepath.Ext(p.input), ".mkv") || !strings.EqualFold(filepath.Ext(p.output), ".mp4") ||
		v.TimeBase != "1/1000" || v.Rate != v.BaseRate {
		return nil
	}
	num, den, _ := strings.Cut(v.Rate, "/")
	n, _ := strconv.Atoi(num)
	d, _ := strconv.Atoi(den)
	if n <= 0 || d <= 0 || n > math.MaxInt32/1000 || d > n || n > 500*d {
		return nil
	}
	// Each millisecond and each frame span an exact number of ticks.
	scale, step := n*1000, d*1000
	stamp := fmt.Sprintf("if(eq(TS,NOPTS),NOPTS,STARTPTS+round((TS-STARTPTS)/%d)*%d)", step, step)
	filter := fmt.Sprintf("setts=time_base=1/%d:prescale=1:pts='%s':dts='%s':duration=%d", scale, stamp, stamp, step)
	return []string{"-bsf:v", filter, "-video_track_timescale", strconv.Itoa(scale)}
}
