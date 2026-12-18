//go:build windows

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func testMediaTools(t *testing.T) mediaTools {
	t.Helper()
	tools, err := findMediaTools(".")
	if err != nil {
		t.Skip(err)
	}
	return tools
}

func (tools mediaTools) exportForTest(t *testing.T, req exportRequest) {
	t.Helper()
	var progress float64
	err := tools.runExport(t.Context(), req, func(v float64) {
		if !(v >= progress && v <= 1) {
			t.Errorf("progress %f after %f", v, progress)
		}
		progress = v
	})
	if err != nil {
		t.Fatal(err)
	}
	if progress != 1 {
		t.Errorf("final progress %f", progress)
	}
}

func TestExportIntervals(t *testing.T) {
	size := image.Pt(160, 96)
	r := exportRequest{input: "video.mkv", output: filepath.Join(t.TempDir(), "out.mkv"),
		source: size, crop: image.Rectangle{Max: size}, duration: 10}

	for _, parts := range [][]span{
		nil, {}, {{-1, 1}}, {{1, 1}}, {{3, 2}}, {{0, 11}},
		{{0, 3}, {2, 4}}, {{5, 6}, {1, 2}}, {{0, math.NaN()}},
	} {
		r.parts = parts
		if err := r.validate(); err == nil {
			t.Errorf("accepted invalid intervals %v", parts)
		}
	}
	r.parts = []span{{0, 10}}
	if err := r.validate(); err != nil || r.trimmed() {
		t.Fatalf("full recording: %v", err)
	}
	r.parts = []span{{0, 2}, {9, 10}}
	if err := r.validate(); err != nil || !r.trimmed() || spanDuration(r.parts) != 3 {
		t.Fatalf("interior cut: %v", err)
	}
}

// Use the original local OBS file only when explicitly selected. Exercise
// the same path as the application, including publication and cancellation.
func TestExportRecording(t *testing.T) {
	input := os.Getenv("MONTO_TEST_VIDEO")
	if input == "" {
		t.Skip("MONTO_TEST_VIDEO is unset")
	}
	tools := testMediaTools(t)
	src, err := tools.inspect(t.Context(), input)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "Мой фрагмент"+filepath.Ext(input))
	size := src.frameSize()
	r := exportRequest{input: input, output: path, source: size, crop: image.Rectangle{Max: size}.Inset(18),
		parts: []span{{3.719, 4.219}}, duration: src.duration}
	if r.duration < r.end() || r.crop.Empty() {
		t.Skip("recording too small")
	}
	tools.exportForTest(t, r)
	report := exportTool(t, tools.probe, "-select_streams", "V:0", "-count_frames", "-show_entries", "stream=width,height,avg_frame_rate,color_space,nb_read_frames", "-of", "csv=p=0", path)
	t.Logf("export %s", strings.TrimSpace(string(report)))
	if err = tools.runExport(t.Context(), r, func(float64) {}); err == nil {
		t.Fatal("existing output replaced")
	}
	t.Run("trim", func(t *testing.T) {
		cut := r
		cut.crop = image.Rectangle{Max: size}
		cut.output = filepath.Join(t.TempDir(), "trim"+filepath.Ext(input))
		tools.exportForTest(t, cut)
		type video struct {
			Streams []mediaStream
			Format  struct {
				Start float64 `json:"start_time,string"`
			}
			Frames []struct {
				PTS float64 `json:"best_effort_timestamp_time,string"`
			}
		}
		probe := func(path string, args ...string) video {
			args = append(args, "-select_streams", "V:0", "-show_entries",
				"format=start_time:stream=codec_name,width,height,pix_fmt:frame=best_effort_timestamp_time", "-of", "json", path)
			var v video
			if err := json.Unmarshal(exportTool(t, tools.probe, args...), &v); err != nil || len(v.Streams) != 1 {
				t.Fatalf("cannot inspect %s: %v", path, err)
			}
			return v
		}
		// Read past the cut for reordered frames, without decoding the entire recording.
		in := probe(input, "-read_intervals", fmt.Sprintf("%%+%.6f", cut.end()+1))
		out := probe(cut.output)
		want := 0
		for _, f := range in.Frames {
			if f.PTS >= in.Format.Start+cut.start() && f.PTS < in.Format.Start+cut.end() {
				want++
			}
		}
		if want == 0 || len(out.Frames) != want || out.Streams[0] != in.Streams[0] {
			t.Fatalf("trim got %d frames %+v, want %d %+v", len(out.Frames), out.Streams[0], want, in.Streams[0])
		}
		rate := exportTool(t, tools.probe, "-show_entries", "format=bit_rate:stream=avg_frame_rate", "-select_streams", "V:0", "-of", "compact=p=0", cut.output)
		t.Logf("[%.3f, %.3f) preserved %d frames, %s", cut.start(), cut.end(), want, strings.TrimSpace(string(rate)))
	})
	if r.duration >= 29 {
		t.Run("wide-gaps", func(t *testing.T) {
			cut := r
			cut.output = filepath.Join(t.TempDir(), "Склейка.mp4")
			cut.parts = []span{{3, 4}, {16, 17}, {28, 29}}
			tools.exportForTest(t, cut)
			report := exportTool(t, tools.probe, "-select_streams", "V:0", "-count_frames",
				"-show_entries", "stream=nb_read_frames", "-of", "csv=p=0", cut.output)
			var frames int
			if _, err := fmt.Sscan(string(report), &frames); err != nil || frames == 0 {
				t.Fatalf("no decoded frames: %q", report)
			}
			if grid, ok := src.grid(); ok && grid.fps == math.Trunc(grid.fps) && grid.origin == 0 && frames != 3*int(grid.fps) {
				t.Errorf("expected %.0f frames in 3 seconds, got %d", 3*grid.fps, frames)
			}
			t.Logf("published %d decoded frames, %s", frames, cut.crop.Size())
		})
	}
	r.output = filepath.Join(dir, "cancel"+filepath.Ext(input))
	r.parts = []span{{r.start(), r.duration}}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	err = tools.runExport(ctx, r, func(n float64) {
		if n > 0 && n < 1 {
			cancel()
		}
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation, got %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 || entries[0].Name() != filepath.Base(path) {
		t.Fatalf("export left files: %v, %v", entries, err)
	}
}

func TestJoinVariableRate(t *testing.T) {
	tools := testMediaTools(t)
	ctx := t.Context()
	dir := t.TempDir()
	in := filepath.Join(dir, "variable.mp4")
	// 120 FPS for the first 3 s, then keep every other frame at its
	// original timestamp. Both intervals are exactly half a second.
	exportTool(t, tools.ffmpeg, "-f", "lavfi", "-i", "testsrc2=s=160x96:r=120:d=12",
		"-vf", "select='lt(t,3)+not(mod(n,2))'", "-fps_mode:v", "passthrough",
		"-c:v", "libx264", "-g", "120", in)
	src, err := tools.inspect(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	full := image.Rect(0, 0, 160, 96)
	r := exportRequest{input: in, output: filepath.Join(dir, "out.mp4"), duration: src.duration,
		source: full.Size(), crop: full, parts: []span{{0.2, 0.7}, {11.2, 11.7}}}
	plan, err := tools.planExport(ctx, r, src)
	if err != nil || src.video.Rate == src.video.BaseRate || tools.sparseInput(ctx, plan) != "" {
		t.Fatalf("expected continuous VFR input: %+v, %v", src.video, err)
	}
	tools.exportForTest(t, r)
	var data struct {
		Frames []struct {
			PTS float64 `json:"best_effort_timestamp_time,string"`
		}
	}
	raw := exportTool(t, tools.probe, "-select_streams", "V:0", "-show_entries",
		"frame=best_effort_timestamp_time", "-of", "json", r.output)
	if err := json.Unmarshal(raw, &data); err != nil || len(data.Frames) != 90 {
		t.Fatalf("expected 60 + 30 frames, got %d: %v", len(data.Frames), err)
	}
	for i, frame := range data.Frames {
		want := float64(i) / 120
		if i >= 60 {
			want = 0.5 + float64(i-60)/60
		}
		if math.Abs(frame.PTS-want) > 1e-5 {
			t.Fatalf("frame %d at %.6f, want %.6f", i, frame.PTS, want)
		}
	}
}

func TestExportIntegration(t *testing.T) {
	tools := testMediaTools(t)
	ffmpeg, probe := tools.ffmpeg, tools.probe
	for _, src := range []struct {
		ext, audio string
		fps        int
	}{
		{".mp4", "aac", 240}, {".mkv", "pcm_s16le", 180},
		{".mov", "pcm_s24le", 240}, {".avi", "pcm_s16le", 180},
	} {
		t.Run(fmt.Sprintf("%dfps%s", src.fps, src.ext), func(t *testing.T) {
			work := t.TempDir()
			input := filepath.Join(work, "input"+src.ext)
			// A single GOP with white markers on the first and last frames of [0.25, 1.25).
			video := fmt.Sprintf("testsrc2=s=160x96:r=%d:d=2,drawbox=c=white:t=fill:enable='eq(n,%d)+eq(n,%d)'",
				src.fps, src.fps/4, 5*src.fps/4-1)
			exportTool(t, ffmpeg, "-f", "lavfi", "-i", video, "-f", "lavfi", "-i", "sine=r=48000:d=2",
				"-map", "0:v", "-map", "1:a", "-map", "1:a",
				"-c:v", "libx264", "-preset", "ultrafast", "-g", "900", "-sc_threshold", "0", "-c:a", src.audio, input)
			full := image.Rect(0, 0, 160, 96)
			for _, tc := range []struct {
				name string
				crop image.Rectangle
			}{
				{"mute", full}, {"trim", full},
				{"crop", image.Rect(8, 6, 152, 90)}, {"odd", image.Rect(7, 5, 152, 90)},
				{"offset", image.Rect(7, 5, 151, 89)},
			} {
				t.Run(tc.name, func(t *testing.T) {
					out := filepath.Join(work, tc.name+src.ext)
					req := exportRequest{input: input, output: out, source: full.Size(), crop: tc.crop,
						parts: []span{{0.25, 1.25}}, duration: 2, mute: tc.name == "mute"}
					if req.mute {
						req.parts = []span{{0, req.duration}}
					}
					tools.exportForTest(t, req)
					checkExportFrames(t, probe, req, src.fps)
					if req.mute {
						hash := func(path string) []byte {
							return exportTool(t, ffmpeg, "-i", path, "-map", "0:v:0", "-c:v", "copy", "-f", "hash", "-hash", "sha256", "-")
						}
						if !bytes.Equal(hash(input), hash(out)) {
							t.Fatal("muting changed the compressed video")
						}
						return
					}
					gray := exportTool(t, ffmpeg, "-i", out, "-an", "-vf", "scale=8:8:flags=area,format=gray",
						"-fps_mode", "passthrough", "-threads:v", "1", "-f", "rawvideo", "-")
					if len(gray) != src.fps*64 || gray[0] < 235 || gray[len(gray)-1] < 235 {
						t.Fatal("trim did not preserve both boundary markers")
					}
				})
			}
		})
	}
}

func checkExportFrames(t *testing.T, probe string, req exportRequest, fps int) {
	t.Helper()
	var info struct {
		Streams []struct {
			Type string `json:"codec_type"`
		}
		Frames []struct {
			Type          string  `json:"media_type"`
			PTS           float64 `json:"best_effort_timestamp_time,string"`
			Width, Height int
			Format        string `json:"pix_fmt"`
			Samples       int    `json:"nb_samples"`
		}
	}
	data := exportTool(t, probe, "-show_frames", "-show_streams", "-show_entries",
		"stream=codec_type:frame=media_type,best_effort_timestamp_time,width,height,pix_fmt,nb_samples", "-of", "json", req.output)
	if err := json.Unmarshal(data, &info); err != nil {
		t.Fatal(err)
	}
	audio := 0
	for _, stream := range info.Streams {
		if stream.Type == "audio" {
			audio++
		}
	}
	if (req.mute && audio != 0) || (!req.mute && audio != 2) {
		t.Fatalf("unexpected audio stream count %d (mute=%v)", audio, req.mute)
	}
	var first float64
	frames, samples := 0, 0
	for _, f := range info.Frames {
		switch f.Type {
		case "audio":
			samples += f.Samples
		case "video":
			if frames == 0 {
				first = f.PTS
				odd := (req.crop.Dx()|req.crop.Dy())%2 == 1
				if image.Pt(f.Width, f.Height) != req.crop.Size() || (odd && f.Format != "yuv444p") || (!odd && f.Format != "yuv420p") {
					t.Fatalf("unexpected video %dx%d %s", f.Width, f.Height, f.Format)
				}
			}
			// Matroska timestamps can be quantized to milliseconds.
			if math.Abs(f.PTS-first-float64(frames)/float64(fps)) > 0.0015 {
				t.Fatalf("frame %d at %.6f s, expected %d FPS", frames, f.PTS-first, fps)
			}
			frames++
		}
	}
	// These fixtures retain a whole number of frames. Accumulating tiny
	// spans can leave the floating-point duration just below one second.
	duration := spanDuration(req.parts)
	if want := int(math.Round(duration * float64(fps))); frames != want {
		t.Errorf("got %d frames, want %d", frames, want)
	}
	if !req.mute && math.Abs(float64(samples)-48000*duration*float64(audio)) > 2048*float64(audio) {
		t.Errorf("expected %.3f s per audio track plus codec padding, got %d total samples", duration, samples)
	}
}

func exportTool(t *testing.T, path string, args ...string) []byte {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), path, append([]string{"-v", "error"}, args...)...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("%s: %v %s", filepath.Base(path), err, stderr.String())
	}
	return out
}
