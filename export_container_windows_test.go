package main

import (
	"encoding/json"
	"fmt"
	"image"
	"math"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestExportChangeContainer(t *testing.T) {
	tools := testMediaTools(t)
	for _, src := range []struct {
		from, to, format string
		fps              int
	}{
		{".mkv", ".mp4", "mp4", 180},
		{".mkv", ".mp4", "mp4", 240},
		{".mov", ".mp4", "mp4", 240},
	} {
		t.Run(fmt.Sprintf("%dfps%s_to%s", src.fps, src.from, src.to), func(t *testing.T) {
			dir := t.TempDir()
			input := filepath.Join(dir, "source"+src.from)
			exportTool(t, tools.ffmpeg, "-f", "lavfi", "-i", fmt.Sprintf("testsrc2=s=160x96:r=%d:d=2", src.fps),
				"-f", "lavfi", "-i", "sine=f=337:r=48000:d=2", "-f", "lavfi", "-i", "sine=f=941:r=48000:d=2",
				"-map", "0:v", "-map", "1:a", "-map", "2:a", "-c:v", "libx264", "-preset", "veryfast",
				"-bf", "3", "-g", "900", "-sc_threshold", "0", "-c:a", "aac", "-avoid_negative_ts", "disabled", input)
			// Hash each compressed stream separately so muxer interleaving and timestamps
			// do not affect the comparison, but track swaps and re-encoding do.
			hashes := func(t *testing.T, path string) []string {
				t.Helper()
				out := exportTool(t, tools.ffmpeg, "-i", path, "-map", "0:V:0", "-map", "0:a?", "-c", "copy",
					"-f", "streamhash", "-hash", "sha256", "-")
				var hashes []string
				for line := range strings.Lines(string(out)) {
					if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
						hashes = append(hashes, line)
					}
				}
				return hashes
			}
			original := hashes(t, input)
			if len(original) != 3 {
				t.Fatalf("expected video and two AAC tracks, got %v", original)
			}
			full := image.Rect(0, 0, 160, 96)
			for _, tc := range []struct {
				name  string
				crop  image.Rectangle
				parts []span
				mute  bool
			}{
				{"remux", full, []span{{0, 2}}, false},
				{"mute", full, []span{{0, 2}}, true},
				{"trim-crop", full.Inset(8), []span{{0.25, 1.25}}, false},
				{"join", full, []span{{0, 0.5}, {1.5, 2}}, false},
				{"off-grid", full, []span{{0.219, 0.447}, {0.615, 1.387}}, false},
			} {
				t.Run(tc.name, func(t *testing.T) {
					r := exportRequest{input: input, output: filepath.Join(dir, tc.name+src.to), duration: 2,
						source: full.Size(), crop: tc.crop, parts: tc.parts, mute: tc.mute}
					tools.exportForTest(t, r)
					var report struct {
						Format struct {
							Name string `json:"format_name"`
						}
						Streams []mediaStream
					}
					raw := exportTool(t, tools.probe, "-show_entries", "format=format_name:stream=codec_name,width,height,avg_frame_rate,sample_rate", "-of", "json", r.output)
					if err := json.Unmarshal(raw, &report); err != nil {
						t.Fatal(err)
					}
					want := original
					if tc.mute {
						want = original[:1]
					}
					if !slices.Contains(strings.Split(report.Format.Name, ","), src.format) || len(report.Streams) != len(want) {
						t.Fatalf("expected %s with %d streams, got %s", src.format, len(want), raw)
					}
					v := report.Streams[0]
					// The last frame's duration can round by one Matroska tick.
					if v.Codec != "h264" || image.Pt(v.Width, v.Height) != tc.crop.Size() || math.Abs(streamRatio(v.Rate)/float64(src.fps)-1) > 0.0015 {
						t.Errorf("unexpected video stream: %+v", v)
					}
					for _, a := range report.Streams[1:] {
						if a.Codec != "aac" || a.SampleRate != "48000" {
							t.Errorf("unexpected audio stream: %+v", a)
						}
					}
					if len(tc.parts) == 1 && tc.parts[0] == (span{0, 2}) {
						if got := hashes(t, r.output); !slices.Equal(got, want) {
							t.Fatalf("compressed streams changed: got %v, want %v", got, want)
						}
					} else {
						checkExportFrames(t, tools.probe, r, src.fps)
					}
				})
			}
		})
	}
}

func TestContainerTiming(t *testing.T) {
	p := exportPlan{exportRequest: exportRequest{input: "OBS.MKV", output: "recording.MP4"}}
	p.src.video = mediaStream{Rate: "60000/1001", BaseRate: "60000/1001", TimeBase: "1/1000"}
	if len(p.videoTiming()) == 0 {
		t.Fatal("missing clock for a fractional frame rate")
	}
	p.src.video.BaseRate = "60/1"
	if len(p.videoTiming()) != 0 {
		t.Fatal("changing the clock for a variable rate")
	}
	p.src.video.BaseRate = p.src.video.Rate
	p.output = "copy.mkv"
	if len(p.videoTiming()) != 0 {
		t.Fatal("applying MP4 options to Matroska")
	}
}

func TestMP4MixedAudio(t *testing.T) {
	tools := testMediaTools(t)
	dir := t.TempDir()
	input := filepath.Join(dir, "Две дорожки.mkv")
	// MP4 accepts the first AAC track but not unsigned 8-bit PCM.
	exportTool(t, tools.ffmpeg, "-f", "lavfi", "-i", "testsrc2=s=160x96:r=180:d=2",
		"-f", "lavfi", "-i", "sine=f=337:r=48000:d=2",
		"-f", "lavfi", "-i", "sine=f=941:r=48000:d=2",
		"-map", "0:v", "-map", "1:a", "-map", "2:a", "-c:v", "libx264",
		"-c:a:0", "aac", "-c:a:1", "pcm_u8", "-avoid_negative_ts", "disabled", input)
	full := image.Rect(0, 0, 160, 96)
	for _, tc := range []struct {
		name  string
		parts []span
	}{
		{"full", []span{{0, 2}}},
		{"trim", []span{{0.25, 1.25}}},
		{"join", []span{{0.25, 0.75}, {1.25, 1.75}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := exportRequest{input: input, output: filepath.Join(dir, tc.name+".mp4"),
				source: full.Size(), crop: full, duration: 2, parts: tc.parts}
			tools.exportForTest(t, r)
			got, err := tools.inspect(t.Context(), r.output)
			if err != nil || len(got.audio) != 2 || got.audio[0].Codec != "aac" || got.audio[1].Codec != "aac" {
				t.Fatalf("unexpected tracks %+v, %v", got.audio, err)
			}
			if !r.trimmed() {
				hash := func(path string) string {
					return string(exportTool(t, tools.ffmpeg, "-i", path, "-map", "0:a:0", "-c", "copy", "-f", "hash", "-"))
				}
				if hash(input) != hash(r.output) {
					t.Fatal("compatible audio was transcoded")
				}
			}
			checkExportFrames(t, tools.probe, r, 180)
		})
	}
}
