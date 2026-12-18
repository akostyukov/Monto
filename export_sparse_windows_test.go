package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Bypass the retry here. Both inputs must succeed independently and
// produce the same encoded packets, timestamps and stream headers.
func checkSparseExport(t *testing.T, tools mediaTools, r exportRequest, src mediaInfo, reads int) {
	t.Helper()
	ctx := t.Context()
	start := time.Now()
	plan, err := tools.planExport(ctx, r, src)
	if err != nil {
		t.Fatal(err)
	}
	// Exercise both decoders on small fixtures, even below the threshold
	// at which it pays to launch a separate probe in production.
	if !plan.worthSeeking() {
		if plan.inputList != "" {
			t.Fatal("unnecessary probe for a tiny input")
		}
		plan.inputList = tools.sparseInput(ctx, plan)
	}
	probeTime := time.Since(start)
	if n := strings.Count(plan.inputList, "outpoint "); n != reads {
		t.Fatalf("got %d read intervals, want %d, source %+v, list %s", n, reads, src.video, plan.inputList)
	}
	encode := func(file string) ([]byte, time.Duration) {
		t.Helper()
		start := time.Now()
		if err := tools.encode(ctx, plan, file, func(float64) {}); err != nil {
			t.Fatal(err)
		}
		elapsed := time.Since(start)
		got, err := tools.inspect(ctx, file)
		if err != nil {
			t.Fatal(err)
		}
		if err := plan.checkResult(got); err != nil {
			t.Fatal(err)
		}
		hashes := exportTool(t, tools.ffmpeg, "-copyts", "-i", file, "-map", "0:V:0", "-map", "0:a?",
			"-c", "copy", "-hash", "sha256", "-f", "framehash", "-")
		return hashes, elapsed
	}
	got, fast := encode(r.output)
	plan.inputList = ""
	want, normal := encode(filepath.Join(t.TempDir(), "continuous"+filepath.Ext(r.output)))
	if !bytes.Equal(got, want) {
		a, b := strings.Split(string(got), "\n"), strings.Split(string(want), "\n")
		for i := 0; i < min(len(a), len(b)); i++ {
			if a[i] != b[i] {
				t.Fatalf("packet manifest differs on line %d\nfast: %s\nnormal: %s", i+1, a[i], b[i])
			}
		}
		t.Fatalf("packet manifest length %d, expected %d", len(a), len(b))
	}
	video, audio := 0, 0
	for line := range strings.Lines(string(got)) {
		if strings.HasPrefix(line, "0,") {
			video++
		} else if !strings.HasPrefix(line, "#") && strings.TrimSpace(line) != "" {
			audio++
		}
	}
	if video == 0 || !r.mute && len(src.audio) > 0 && audio == 0 {
		t.Fatalf("missing packets: video=%d, audio=%d", video, audio)
	}
	t.Logf("%d video and %d audio packets identical. Continuous %v, sparse %v (probe %v), %.2fx",
		video, audio, normal, fast+probeTime, probeTime, float64(normal)/float64(fast+probeTime))
}

// Include nonzero file clocks, open GOPs, camera rotation, fractional FPS
// and timestamps rounded to milliseconds in Matroska.
func TestSparseSpecialInputs(t *testing.T) {
	tools := testMediaTools(t)
	for _, tc := range []struct {
		name, ext, rate, gop string
		options              []string
		rotation             int
	}{
		{"open-gop", ".mp4", "60", "30", []string{"-x264-params", "open-gop=1"}, 0},
		{"portrait", ".mov", "60", "30", nil, 90},
		{"fractional", ".mov", "30000/1001", "30", nil, 180},
		{"offset-ms", ".mkv", "240", "240", []string{"-avoid_negative_ts", "make_non_negative"}, 0},
		{"offset-5s", ".mkv", "60", "30", []string{"-output_ts_offset", "5"}, 0},
		{"300fps", ".mkv", "300", "240", nil, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			in := filepath.Join(dir, "in"+tc.ext)
			args := []string{"-f", "lavfi", "-i", "testsrc2=s=160x96:r=" + tc.rate + ":d=20",
				"-f", "lavfi", "-i", "sine=r=48000:d=20", "-c:v", "libx264", "-preset", "veryfast",
				"-g", tc.gop, "-sc_threshold", "0", "-bf", "3", "-b_strategy", "0", "-c:a", "aac",
				"-avoid_negative_ts", "disabled"}
			args = append(args, tc.options...)
			exportTool(t, tools.ffmpeg, append(args, in)...)
			if tc.rotation != 0 {
				rotated := filepath.Join(dir, "rotated"+tc.ext)
				exportTool(t, tools.ffmpeg, "-display_rotation:v:0", fmt.Sprint(tc.rotation), "-i", in, "-c", "copy", rotated)
				in = rotated
			}
			src, err := tools.inspect(t.Context(), in)
			if err != nil {
				t.Fatal(err)
			}
			if strings.HasPrefix(tc.name, "offset-") && src.startTime == "0.000000" {
				t.Fatal("fixture is missing the intended start offset")
			}
			// At 60 FPS the first internal cut lands at 3.733333... s.
			// Rounding an AAC timestamp there to 3.733 s used to keep two
			// packets at the same output position when writing MP4.
			r := exportRequest{input: in, output: filepath.Join(dir, "clip.mp4"),
				source: src.frameSize(), crop: image.Rectangle{Max: src.frameSize()}, duration: src.duration,
				parts: []span{{3.219, 3.719}, {19, 19.5}}}
			checkSparseExport(t, tools, r, src, 2)
			checkAACClock(t, tools, r, "a:0")
		})
	}
}

func TestSparseRecording(t *testing.T) {
	input := os.Getenv("MONTO_TEST_VIDEO")
	if input == "" {
		t.Skip("MONTO_TEST_VIDEO is unset")
	}
	tools := testMediaTools(t)
	src, err := tools.inspect(t.Context(), input)
	if err != nil {
		t.Fatal(err)
	}
	if src.duration < 29.219 {
		t.Skip("requires a 30-second recording")
	}
	size := src.frameSize()
	r := exportRequest{input: input, output: filepath.Join(t.TempDir(), "clip"+filepath.Ext(input)),
		duration: src.duration, source: size, crop: image.Rectangle{Max: size},
		parts: []span{{0.219, 1.219}, {28.219, 29.219}}}
	checkSparseExport(t, tools, r, src, 2)
}

func TestSparseJoin(t *testing.T) {
	tools := testMediaTools(t)
	for _, tc := range []struct {
		ext string
		fps int
	}{{".mkv", 180}, {".mp4", 240}, {".mov", 60}} {
		t.Run(tc.ext, func(t *testing.T) {
			dir := t.TempDir()
			in := filepath.Join(dir, "Запись 'тест', 35% #1"+tc.ext)
			exportTool(t, tools.ffmpeg, "-f", "lavfi", "-i", fmt.Sprintf("testsrc2=s=160x96:r=%d:d=20", tc.fps),
				"-f", "lavfi", "-i", "sine=r=48000:d=20", "-f", "lavfi", "-i", "sine=r=44100:f=331:d=20",
				"-map", "0:v", "-map", "1:a", "-map", "2:a", "-c:v", "libx264", "-g", fmt.Sprint(tc.fps),
				"-bf", "3", "-b_strategy", "0", "-sc_threshold", "0", "-preset", "veryfast", "-c:a", "aac",
				"-avoid_negative_ts", "disabled", in)
			src, err := tools.inspect(t.Context(), in)
			if err != nil {
				t.Fatal(err)
			}
			full := image.Rect(0, 0, 160, 96)
			for _, cut := range []struct {
				name  string
				parts []span
				mute  bool
				crop  image.Rectangle
			}{
				{"whole-seconds" + tc.ext, []span{{0, 1}, {9, 10}, {19, 20}}, false, full},
				{"off-grid.mp4", []span{{1.217, 1.717}, {8.211, 8.711}, {9.5, 10}, {18.211, 18.711}}, false, full},
				{"muted" + tc.ext, []span{{2.105, 2.605}, {10.105, 10.605}, {19.105, 19.605}}, true, image.Rect(5, 3, 155, 94)},
			} {
				t.Run(cut.name, func(t *testing.T) {
					r := exportRequest{input: in, output: filepath.Join(dir, cut.name), duration: src.duration,
						source: full.Size(), crop: cut.crop, parts: cut.parts, mute: cut.mute}
					checkSparseExport(t, tools, r, src, 3)
				})
			}
		})
	}
}

func TestSparseBatches(t *testing.T) {
	tools := testMediaTools(t)
	dir := t.TempDir()
	const count = 260
	input := filepath.Join(dir, "Много частей.mp4")
	exportTool(t, tools.ffmpeg, "-f", "lavfi", "-i", fmt.Sprintf("color=s=160x96:r=25:d=%d", 6*count),
		"-c:v", "libx264", "-preset", "ultrafast", "-bf", "0", "-g", "25", "-sc_threshold", "0", input)
	src, err := tools.inspect(t.Context(), input)
	if err != nil {
		t.Fatal(err)
	}
	parts := make([]span, count)
	for i := range parts {
		start := float64(i * 6)
		parts[i] = span{start, start + 0.12}
	}
	r := exportRequest{input: input, output: filepath.Join(dir, "clip.mp4"),
		source: src.frameSize(), crop: image.Rectangle{Max: src.frameSize()}, duration: src.duration, parts: parts}
	if (exportPlan{exportRequest: r, src: src}).worthSeeking() {
		t.Fatal("opening hundreds of tiny clips costs more than decoding them")
	}
	checkSparseExport(t, tools, r, src, count)
}

func TestSparseMissingMiddle(t *testing.T) {
	tools := testMediaTools(t)
	ctx := t.Context()
	dir := t.TempDir()
	path := filepath.Join(dir, "source.mp4")
	exportTool(t, tools.ffmpeg, "-f", "lavfi", "-i", "testsrc2=s=160x96:r=60:d=10",
		"-c:v", "libx264", "-g", "60", "-sc_threshold", "0", path)
	src, err := tools.inspect(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	full := image.Rect(0, 0, 160, 96)
	r := exportRequest{input: path, output: filepath.Join(dir, "out.mp4"),
		source: full.Size(), crop: full, duration: 10, mute: true,
		parts: []span{{0, 1}, {4.25, 4.75}, {9, 10}}}
	plan, err := tools.planExport(ctx, r, src)
	if err != nil || plan.inputList != "" {
		t.Fatalf("short gaps should be read consecutively: %v", err)
	}
	// Deliberately omit the middle half-second but keep the final PTS.
	plan.inputList = plan.concatList(path, 0, []span{{1.25, 8.5}})
	err = tools.encode(ctx, plan, filepath.Join(dir, "wrong.mp4"), func(float64) {})
	if err == nil || !strings.Contains(err.Error(), "120 кадров из 150") {
		t.Fatalf("missing middle frames undetected: %v", err)
	}
	last := 0.0
	err = tools.encodeChecked(ctx, plan, r.output, func(progress float64) {
		if progress <= last || progress >= 1 {
			t.Errorf("retry progress %.3f after %.3f", progress, last)
		}
		last = progress
	})
	if err != nil {
		t.Fatal(err)
	}
	checkExportFrames(t, tools.probe, r, 60)
}

func TestSparseFallback(t *testing.T) {
	tools := testMediaTools(t)
	dir := t.TempDir()
	input := filepath.Join(dir, "long-gop.mp4")
	exportTool(t, tools.ffmpeg, "-f", "lavfi", "-i", "testsrc2=s=160x96:r=60:d=10",
		"-c:v", "libx264", "-g", "900", "-sc_threshold", "0", input)
	full := image.Rect(0, 0, 160, 96)
	r := exportRequest{input: input, output: filepath.Join(dir, "joined.mp4"), duration: 10,
		source: full.Size(), crop: full, parts: []span{{0, 1}, {9, 10}}, mute: true}
	src, err := tools.inspect(t.Context(), input)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := tools.planExport(t.Context(), r, src)
	if err != nil || tools.sparseInput(t.Context(), plan) != "" {
		t.Fatalf("unsafe seek into a long GOP, error %v", err)
	}
	plan.inputList = "ffconcat version 1.0\nfile 'missing.mp4'\n"
	if err := tools.encodeChecked(t.Context(), plan, r.output, func(float64) {}); err != nil {
		t.Fatal(err)
	}
	checkExportFrames(t, tools.probe, r, 60)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err = tools.encodeChecked(ctx, plan, filepath.Join(dir, "cancel.mp4"), func(float64) { t.Fatal("cancelled job retried") })
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled: %v", err)
	}
}

func TestSparseVideoCodecs(t *testing.T) {
	tools := testMediaTools(t)
	for _, tc := range []struct {
		name string
		ext  string
		args []string
	}{
		{"HEVC", ".mp4", []string{"-c:v", "libx265", "-preset", "ultrafast", "-pix_fmt", "yuv420p10le", "-x265-params", "pools=2:frame-threads=2:log-level=error:keyint=30"}},
		{"AV1", ".mkv", []string{"-c:v", "libaom-av1", "-cpu-used", "8", "-row-mt", "1", "-threads", "2", "-crf", "38"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			in := filepath.Join(dir, "in"+tc.ext)
			args := []string{"-f", "lavfi", "-i", "testsrc2=s=128x72:r=30:d=10",
				"-itsoffset", "0.1", "-f", "lavfi", "-i", "sine=r=48000:d=9.9"}
			args = append(args, tc.args...)
			exportTool(t, tools.ffmpeg, append(args, "-g", "30", "-c:a", "aac", "-avoid_negative_ts", "disabled", in)...)
			src, err := tools.inspect(t.Context(), in)
			if err != nil {
				t.Fatal(err)
			}
			full := image.Rect(0, 0, 128, 72)
			r := exportRequest{input: in, output: filepath.Join(dir, "clip.mp4"), duration: src.duration,
				source: full.Size(), crop: full, parts: []span{{0.1, 0.6}, {9.210, 9.710}}}
			checkSparseExport(t, tools, r, src, 2)
			if tc.name == "HEVC" {
				r.output = filepath.Join(dir, "three.mp4")
				r.parts = []span{{0, 0.5}, {6.1, 6.6}, {9.210, 9.710}}
				checkSparseExport(t, tools, r, src, 2)
			}
		})
	}
}
