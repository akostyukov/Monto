package main

import (
	"image"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSourceIdentity(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "source.mp4")
	write := func(content string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("first")
	r := exportRequest{input: path}
	if err := r.verifySource(); err != nil {
		t.Fatal(err)
	}
	if err := r.verifySource(); err != nil {
		t.Fatal("unchanged", err)
	}
	if err := os.Rename(path, path+".old"); err != nil {
		t.Fatal(err)
	}
	if err := r.verifySource(); err == nil {
		t.Fatal("missing source was accepted")
	}
	write("other")
	stamp := r.original.ModTime()
	if err := os.Chtimes(path, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	if err := r.verifySource(); err == nil {
		t.Fatal("replacement with the same size and timestamp was accepted")
	}
	if _, err := recordingInfo(dir); err == nil {
		t.Fatal("directory was accepted as video")
	}
}

func TestSourceChangedDuringExport(t *testing.T) {
	tools := testMediaTools(t)
	dir := t.TempDir()
	input := filepath.Join(dir, "source.mkv")
	exportTool(t, tools.ffmpeg, "-f", "lavfi", "-i", "testsrc2=s=160x96:r=180:d=2", "-c:v", "libx264", input)
	full := image.Rect(0, 0, 160, 96)
	r := exportRequest{input: input, output: filepath.Join(dir, "result.mkv"),
		source: full.Size(), crop: full, duration: 2, parts: []span{{0, 1}}}
	if err := r.verifySource(); err != nil {
		t.Fatal(err)
	}
	changed := false
	err := tools.runExport(t.Context(), r, func(n float64) {
		if !changed && n < 1 {
			at := r.original.ModTime().Add(-time.Hour)
			if err := os.Chtimes(input, at, at); err != nil {
				t.Fatal(err)
			}
			changed = true
		}
		if n >= 1 {
			t.Fatal("unpublished export reported 100%")
		}
	})
	if !changed || err == nil || !strings.Contains(err.Error(), "изменился") {
		t.Fatalf("changed during encode=%v: %v", changed, err)
	}
	err = tools.runExport(t.Context(), r, func(float64) { t.Fatal("started encoding stale source") })
	if err == nil || !strings.Contains(err.Error(), "изменился") {
		t.Fatalf("changed before encode: %v", err)
	}
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != 1 || files[0].Name() != filepath.Base(input) {
		t.Fatalf("unexpected files %v, %v", files, err)
	}
}

func TestResultDuration(t *testing.T) {
	p := exportPlan{
		exportRequest: exportRequest{duration: 20, parts: []span{{0, 1}, {18, 19}}},
		src:           mediaInfo{video: mediaStream{Duration: 20, Rate: "180/1", BaseRate: "180/1"}},
	}
	for _, tc := range []struct {
		video, container float64
		ok               bool
	}{
		{2, 2.021, true}, {0, 2.021, true}, {1.994, 2, true},
		{0, 0, false}, {0.25, 2, false}, {2, 19, false}, {19, 19, false}, {math.NaN(), 2, false},
	} {
		got := mediaInfo{video: mediaStream{Duration: tc.video}, duration: tc.container}
		if err := p.checkDuration(got); (err == nil) != tc.ok {
			t.Errorf("duration %+v, error %v", tc, err)
		}
	}
	p.src.startTime, p.src.video.StartTime, p.src.video.Duration = "0", "0.5", 18
	if err := p.checkDuration(mediaInfo{video: mediaStream{Duration: 1}, duration: 2}); err != nil {
		t.Fatal("delayed video and longer audio track", err)
	}
}
