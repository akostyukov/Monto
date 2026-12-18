package main

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"image"
	"math"
	"path/filepath"
	"testing"
)

func TestExportJoin(t *testing.T) {
	tools := testMediaTools(t)
	for _, src := range []struct {
		ext, audio string
		fps        int
	}{
		{".mp4", "aac", 240}, {".mkv", "aac", 180},
		{".mov", "aac", 240}, {".avi", "pcm_s16le", 180},
	} {
		t.Run(fmt.Sprintf("%dfps%s", src.fps, src.ext), func(t *testing.T) {
			dir := t.TempDir()
			input := filepath.Join(dir, "source"+src.ext)
			// Ten 20-pixel stripes encode the original frame number in binary.
			video := fmt.Sprintf("nullsrc=s=200x108:r=%d:d=3,geq=lum='16+219*mod(floor(N/pow(2,floor(X/20))),2)':cb=128:cr=128", src.fps)
			// Each track has a 50 ms beep every half second, at a distinct offset.
			beeps := func(offset string) string {
				return "aevalsrc='0.4*sin(2*PI*880*t)*between(mod(t,0.5)," + offset + "," + offset + "+0.05)':s=48000:d=3"
			}
			exportTool(t, tools.ffmpeg, "-f", "lavfi", "-i", video,
				"-f", "lavfi", "-i", beeps("0.35"), "-f", "lavfi", "-i", beeps("0.42"),
				"-map", "0:v", "-map", "1:a", "-map", "2:a", "-c:v", "libx264", "-preset", "veryfast",
				"-bf", "3", "-b_strategy", "0", "-g", "900", "-sc_threshold", "0", "-c:a", src.audio, "-avoid_negative_ts", "disabled", input)
			types := exportTool(t, tools.probe, "-select_streams", "V:0", "-show_entries", "frame=pict_type", "-of", "csv=p=0", input)
			if !bytes.Contains(types, []byte("B")) {
				t.Fatal("test source has no B-frames")
			}
			full := image.Rect(0, 0, 200, 108)
			three := []span{{0.25, 0.5}, {0.75, 1}, {1.25, 1.75}}
			// Keep every third frame. This also exceeds the Windows command
			// length limit if filter expressions are passed inline.
			many := make([]span, src.fps)
			for i := range many {
				many[i] = span{(float64(3*i) + 0.5) / float64(src.fps), (float64(3*i) + 1.5) / float64(src.fps)}
			}
			for _, tc := range []struct {
				name  string
				parts []span
				crop  image.Rectangle
				beeps []float64
			}{
				{"three", three, full, []float64{0.10, 0.35, 0.60}},
				{"off-grid", []span{{1.249, 1.499}, {1.749, 1.999}, {2.249, 2.749}}, full, []float64{0.101, 0.351, 0.601}},
				{"remove-middle", []span{{0, 0.5}, {2.5, 3}}, full, []float64{0.35, 0.85}},
				{"crop-muted", three, image.Rect(5, 3, 196, 104), nil},
				{"many", many, full, nil},
			} {
				t.Run(tc.name, func(t *testing.T) {
					r := exportRequest{input: input, output: filepath.Join(dir, tc.name+src.ext), source: full.Size(),
						crop: tc.crop, parts: tc.parts, duration: 3, mute: tc.name == "crop-muted"}
					tools.exportForTest(t, r)
					// All cuts retain exactly one second of video and audio.
					checkExportFrames(t, tools.probe, r, src.fps)
					checkJoinedVideo(t, tools, r, src.fps)
					if tc.name == "many" && src.audio == "aac" {
						checkAACClock(t, tools, r, "a:0")
					}
					if !r.mute && src.audio == "pcm_s16le" {
						pcm := exportTool(t, tools.ffmpeg, "-i", r.output, "-map", "0:a:0", "-f", "s16le", "-")
						if len(pcm) != 48000*2 {
							t.Fatalf("expected exactly 1 s of PCM, got %d samples", len(pcm)/2)
						}
					}
					if tc.beeps != nil {
						for track := range 2 {
							checkJoinedAudio(t, tools.ffmpeg, r.output, track, tc.beeps)
						}
					}
				})
			}
		})
	}
}

func checkJoinedVideo(t *testing.T, tools mediaTools, r exportRequest, fps int) {
	t.Helper()
	times := exportTool(t, tools.probe, "-select_streams", "V:0", "-show_entries", "stream=start_time:format=duration", "-of", "csv=p=0", r.output)
	var first, duration float64
	if _, err := fmt.Fscan(bytes.NewReader(times), &first, &duration); err != nil || math.Abs(first) > 0.023 || math.Abs(duration-1) > 0.023 {
		t.Errorf("unexpected video start or container duration: %q", times)
	}
	gray := exportTool(t, tools.ffmpeg, "-i", r.output, "-an", "-vf", "format=gray",
		"-fps_mode", "passthrough", "-threads:v", "1", "-f", "rawvideo", "-")
	w, h := r.crop.Dx(), r.crop.Dy()
	if len(gray) != fps*w*h {
		t.Fatalf("got %d decoded frames, want %d", len(gray)/(w*h), fps)
	}
	frame := 0
	index := func(seconds float64) int { return int(math.Ceil(seconds * float64(fps))) }
	for _, p := range r.parts {
		for i := index(p.from); i < index(p.to); i++ {
			got := 0
			for bit := range 10 {
				x := 20*bit + 10 - r.crop.Min.X
				if gray[(frame*h+h/2)*w+x] > 128 {
					got |= 1 << bit
				}
			}
			if got != i {
				t.Fatalf("frame %d came from source frame %d, want %d", frame, got, i)
			}
			frame++
		}
	}
}

func checkJoinedAudio(t *testing.T, ffmpeg, path string, track int, want []float64) {
	t.Helper()
	// Honour packet timestamps when decoding, including AAC priming and gaps.
	pcm := exportTool(t, ffmpeg, "-i", path, "-map", fmt.Sprintf("0:a:%d", track),
		"-af", "aresample=async=1:first_pts=0:min_hard_comp=0.001", "-ar", "48000", "-ac", "1", "-f", "s16le", "-")
	const tolerance = 1024.0/48000 + 0.001 // One AAC packet and Matroska time rounding.
	var starts []float64
	last := -48000
	for i := 0; i < len(pcm)/2; i++ {
		if int16(binary.LittleEndian.Uint16(pcm[2*i:])) > 3000 {
			if i-last > 2400 {
				starts = append(starts, float64(i)/48000)
			}
			last = i
		}
	}
	if math.Abs(float64(len(pcm))/96000-1) > tolerance || len(starts) != len(want) {
		t.Fatalf("track %d has %d samples and beeps at %v, want 1 s with %d beeps", track, len(pcm)/2, starts, len(want))
	}
	for i, start := range starts {
		expected := want[i] + float64(track)*0.07
		if math.Abs(start-expected) > tolerance {
			t.Errorf("track %d beep %d starts at %.6f s, want %.6f s", track, i, start, expected)
		}
	}
}
