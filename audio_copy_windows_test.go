package main

import (
	"bytes"
	"encoding/json"
	"image"
	"math"
	"path/filepath"
	"slices"
	"testing"
)

func TestAVIPacketCuts(t *testing.T) {
	tools := testMediaTools(t)
	dir := t.TempDir()
	input := filepath.Join(dir, "audio.avi")
	exportTool(t, tools.ffmpeg, "-f", "lavfi", "-i", "testsrc2=s=160x96:r=180:d=2",
		"-f", "lavfi", "-i", "sine=r=48000:d=2", "-map", "0:v", "-map", "1:a", "-map", "1:a",
		"-c:v", "libx264", "-preset", "ultrafast", "-c:a:0", "aac", "-c:a:1", "libmp3lame", input)
	payload := func(path, track string) []byte {
		return exportTool(t, tools.ffmpeg, "-i", path, "-map", track, "-c", "copy", "-f", "data", "-")
	}
	for _, ext := range []string{".avi", ".mp4"} {
		t.Run(ext[1:], func(t *testing.T) {
			r := exportRequest{input: input, output: filepath.Join(dir, "trim"+ext), source: image.Pt(160, 96),
				crop: image.Rect(0, 0, 160, 96), duration: 2, parts: []span{{0.25, 1.25}}}
			tools.exportForTest(t, r)
			// A negative first audio timestamp can insert empty AVI video frames.
			checkExportFrames(t, tools.probe, r, 180)
			for _, track := range []string{"0:a:0", "0:a:1"} {
				got := payload(r.output, track)
				if len(got) == 0 || !bytes.Contains(payload(input, track), got) {
					t.Errorf("compressed packets changed in %s", track)
				}
			}
		})
	}
}

type audioPacket struct {
	PTS      float64 `json:"pts_time,string"`
	Duration float64 `json:"duration_time,string"`
	Hash     string  `json:"data_hash"`
}

func readAudioPackets(t *testing.T, tools mediaTools, path, track string) []audioPacket {
	t.Helper()
	var data struct{ Packets []audioPacket }
	raw := exportTool(t, tools.probe, "-select_streams", track, "-show_packets", "-show_data_hash", "sha256",
		"-show_entries", "packet=pts_time,duration_time,data_hash", "-of", "json", path)
	if err := json.Unmarshal(raw, &data); err != nil || len(data.Packets) == 0 {
		t.Fatalf("cannot read %s in %s: %v", track, path, err)
	}
	return data.Packets
}

// Fixtures here use 48 kHz AAC. After each cut the packet clock must
// continue at the original rate, including sub-millisecond MKV rounding.
func checkAACClock(t *testing.T, tools mediaTools, r exportRequest, track string) {
	t.Helper()
	src := readAudioPackets(t, tools, r.input, track)
	dst := readAudioPackets(t, tools, r.output, track)
	cursor := 0
	var maxDrift float64
	for i, packet := range dst {
		for cursor < len(src) && src[cursor].Hash != packet.Hash {
			cursor++
		}
		if packet.Hash == "" || cursor == len(src) {
			t.Fatalf("%s packet %d missing or reordered", track, i)
		}
		cursor++
		delta := packet.PTS - dst[0].PTS - float64(i)*1024/48000
		maxDrift = max(maxDrift, math.Abs(delta))
		if maxDrift > 0.0021 {
			t.Fatalf("%s packet %d drifted by %.3f ms", track, i, 1000*delta)
		}
	}
	t.Logf("%d original AAC packets in order, peak timestamp deviation %.3f ms", len(dst), 1000*maxDrift)
}

func TestTrimCopiesAAC(t *testing.T) {
	tools := testMediaTools(t)
	for _, ext := range []string{".mp4", ".mkv", ".mov"} {
		t.Run(ext[1:], func(t *testing.T) {
			dir := t.TempDir()
			in, out := filepath.Join(dir, "in"+ext), filepath.Join(dir, "out"+ext)
			// A single long GOP and distinct tones make preroll and track swaps detectable.
			exportTool(t, tools.ffmpeg, "-f", "lavfi", "-i", "testsrc2=s=160x96:r=180:d=2",
				"-f", "lavfi", "-i", "sine=f=331:r=48000:d=2", "-f", "lavfi", "-i", "sine=f=977:r=48000:d=2",
				"-map", "0:v", "-map", "1:a", "-map", "2:a", "-c:v", "libx264", "-preset", "ultrafast",
				"-g", "900", "-sc_threshold", "0", "-c:a", "aac", in)
			r := exportRequest{input: in, output: out, source: image.Pt(160, 96), crop: image.Rect(0, 0, 160, 96),
				parts: []span{{0.759, 1.617}}, duration: 2}
			tools.exportForTest(t, r)
			for _, track := range []string{"a:0", "a:1"} {
				src, dst := readAudioPackets(t, tools, in, track), readAudioPackets(t, tools, out, track)
				const edge = 1024.0/48000 + 0.001 // One AAC packet plus Matroska timestamp precision.
				last := dst[len(dst)-1]
				if math.Abs(dst[0].PTS) > edge || math.Abs(last.PTS+last.Duration-spanDuration(r.parts)) > edge {
					t.Fatalf("%s: unexpected packet interval [%.6f, %.6f)", track, dst[0].PTS, last.PTS+last.Duration)
				}
				matches := func(a, b audioPacket) bool {
					return a.Hash != "" && a.Hash == b.Hash && math.Abs(a.PTS-r.start()-b.PTS) <= 0.0011
				}
				i := slices.IndexFunc(src, func(p audioPacket) bool { return matches(p, dst[0]) })
				if i < 0 || i+len(dst) > len(src) || !slices.EqualFunc(src[i:i+len(dst)], dst, matches) {
					t.Fatalf("%s: AAC payload, packet order or relative timestamps changed", track)
				}
			}
		})
	}
}
