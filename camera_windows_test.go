package main

import (
	"bytes"
	"image"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPortraitMOV(t *testing.T) {
	tools := testMediaTools(t)
	dir := t.TempDir()
	raw := filepath.Join(dir, "raw.mov")
	input := filepath.Join(dir, "Камера 90°.MOV")
	exportTool(t, tools.ffmpeg, "-f", "lavfi", "-i", "testsrc2=s=160x96:r=30000/1001:d=2",
		"-f", "lavfi", "-i", "sine=r=48000:d=2", "-c:v", "prores_ks", "-profile:v", "2",
		"-pix_fmt", "yuv422p10le", "-c:a", "pcm_s24le", raw)
	exportTool(t, tools.ffmpeg, "-display_rotation:v:0", "90", "-i", raw, "-c", "copy", input)
	full := image.Rect(0, 0, 96, 160)
	if _, err := os.Stat("libmpv-2.dll"); err == nil {
		p, _ := openTestVideo(t, input)
		if p.source != full.Size() || p.display != full.Size() {
			t.Fatalf("unexpected portrait preview %v, display %v", p.source, p.display)
		}
	}
	for _, tc := range []struct {
		name, codec string
		crop        image.Rectangle
	}{
		{"copy.mov", "prores", full},
		{"converted.mp4", "h264", full},
		{"crop.mov", "h264", image.Rect(3, 5, 92, 152)},
		{"crop.mp4", "h264", image.Rect(3, 5, 92, 152)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := exportRequest{input: input, output: filepath.Join(dir, tc.name), parts: []span{{0, 2}}, duration: 2,
				source: full.Size(), crop: tc.crop}
			tools.exportForTest(t, r)
			got, err := tools.inspect(t.Context(), r.output)
			if err != nil || got.frameSize() != tc.crop.Size() || got.video.Codec != tc.codec ||
				got.video.Rate != "30000/1001" || !strings.Contains(got.video.Pixels, "10") ||
				len(got.audio) != 1 || got.audio[0].Codec != "pcm_s24le" {
				t.Fatalf("unexpected portrait export %+v, %v", got, err)
			}
			// MOV and MP4 share an FFprobe demuxer name. Check the actual brand.
			brand := exportTool(t, tools.probe, "-show_entries", "format_tags=major_brand", "-of", "csv=p=0", r.output)
			if (strings.TrimSpace(string(brand)) == "qt") != (filepath.Ext(tc.name) == ".mov") {
				t.Fatalf("wrong container brand %q", brand)
			}
		})
	}
}

func TestAVIToMP4(t *testing.T) {
	tools := testMediaTools(t)
	dir := t.TempDir()
	input := filepath.Join(dir, "Две дорожки.AVI")
	exportTool(t, tools.ffmpeg, "-f", "lavfi", "-i", "testsrc2=s=160x96:r=180:d=2",
		"-f", "lavfi", "-i", "anoisesrc=s=17:r=48000:d=2", "-f", "lavfi", "-i", "sine=r=48000:d=2",
		"-map", "0:v", "-map", "1:a", "-map", "2:a", "-c:v", "mpeg4", "-bf", "2", "-vtag", "XVID",
		"-c:a:0", "pcm_s16le", "-c:a:1", "pcm_u8", input)
	pcm := func(path string) []byte {
		return exportTool(t, tools.ffmpeg, "-i", path, "-map", "0:a:0", "-c", "copy", "-f", "s16le", "-")
	}
	source := pcm(input)
	for _, tc := range []struct {
		name  string
		parts []span
	}{
		{"full", []span{{0, 2}}},
		{"half-frame", []span{{0.725, 1.725}}},
		{"joined", []span{{0.25, 0.5}, {0.75, 1}, {1.25, 1.75}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := exportRequest{input: input, output: filepath.Join(dir, tc.name+".mp4"), source: image.Pt(160, 96),
				crop: image.Rect(0, 0, 160, 96), duration: 2, parts: tc.parts}
			tools.exportForTest(t, r)
			got, err := tools.inspect(t.Context(), r.output)
			if err != nil || got.video.Rate != "180/1" || len(got.audio) != 2 ||
				got.audio[0].Codec != "pcm_s16le" || got.audio[1].Codec != "aac" {
				t.Fatalf("unexpected output %+v, %v", got, err)
			}
			var want []byte
			offset := func(t float64) int { return 2 * int(math.Round(t*48000)) }
			for _, part := range tc.parts {
				want = append(want, source[offset(part.from):offset(part.to)]...)
			}
			if !bytes.Equal(pcm(r.output), want) {
				t.Fatal("edited PCM differs from selected input samples")
			}
			checkExportFrames(t, tools.probe, r, 180)
		})
	}
}

func TestMOVDelayedPCM(t *testing.T) {
	tools := testMediaTools(t)
	dir := t.TempDir()
	input := filepath.Join(dir, "delayed.mov")
	exportTool(t, tools.ffmpeg, "-f", "lavfi", "-i", "testsrc2=s=160x96:r=60:d=2",
		"-itsoffset", "0.35", "-f", "lavfi", "-i", "aevalsrc=0.25:s=48000:d=1.65",
		"-c:v", "libx264", "-c:a", "pcm_s16le", input)
	r := exportRequest{input: input, output: filepath.Join(dir, "joined.mp4"), source: image.Pt(160, 96),
		crop: image.Rect(0, 0, 160, 96), duration: 2, parts: []span{{0.1, 0.5}, {1, 1.6}}}
	tools.exportForTest(t, r)
	// Sound starts 350 ms into the source, 250 ms into the selection.
	pcm := exportTool(t, tools.ffmpeg, "-i", r.output, "-map", "0:a:0", "-f", "s16le", "-")
	want := append(make([]byte, 12000*2), bytes.Repeat([]byte{0, 32}, 36000)...)
	if !bytes.Equal(pcm, want) {
		t.Fatalf("unexpected PCM or start delay, got %d samples", len(pcm)/2)
	}
}
