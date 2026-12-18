package main

import (
	"image"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestJoinedPlayback(t *testing.T) {
	t.Run("recording", func(t *testing.T) {
		checkJoinedPlayback(t, os.Getenv("MONTO_TEST_VIDEO"))
	})
	t.Run("240fps", func(t *testing.T) {
		tools := testPlaybackTools(t)
		path := filepath.Join(t.TempDir(), "Съёмка, 240; #1 %.mp4")
		exportTool(t, tools.ffmpeg, "-f", "lavfi", "-i", "testsrc2=s=160x96:r=240:d=5.5",
			"-f", "lavfi", "-i", "sine=r=48000:d=5.5", "-c:v", "libx264", "-preset", "veryfast", "-g", "240", "-c:a", "aac", path)
		checkJoinedPlayback(t, path)
	})
}

func checkJoinedPlayback(t *testing.T, path string) {
	p, wait := openTestVideo(t, path)
	if p.duration < 5 || p.fps < 60 {
		t.Skip("short or low-rate recording")
	}
	v := editor{player: p, video: image.Rectangle{Max: p.source}}
	v.crop.reset(p.source)
	v.wholeVideo()
	original := p.duration
	settled := func() bool {
		return !p.reloading && !p.seek.active() && !p.seek.running && p.seek.queuedStep == 0 && p.paused
	}
	check := func(duration float64) {
		t.Helper()
		wait("edited preview", settled)
		d, ok := p.number("duration")
		if !ok || math.Abs(d-duration) > 0.0011 || math.Abs(p.duration-duration) > 1e-6 || p.emptyRange {
			t.Fatalf("mpv %.6f and timer %.6f, want %.6f, empty %t", d, p.duration, duration, p.emptyRange)
		}
	}
	for i, sec := range []float64{3.8, 4, 4.2, 4.4} {
		p.seekTo(sec, false)
		v.split()
		if len(v.timeline.pieces) != i+2 {
			t.Fatal("split failed", v.timeline.pieces)
		}
	}
	v.pickPiece(3.9)
	v.deletePiece()
	// The first key press while the EDL is being loaded must survive.
	p.step(false)
	wait("queued step across join", func() bool {
		return settled() && p.position < 3.8-ptsEpsilon && p.position >= 3.8-p.frameTolerance()
	})
	check(original - 0.2)
	v.pickPiece(4.1)
	v.deletePiece()
	check(original - 0.4)
	if !p.joined || math.Abs(p.shownTime()-4) > p.frameTolerance() {
		t.Fatal("did not seek to join", p.position)
	}
	p.step(false)
	wait("step back across join", func() bool { return settled() && p.position < 4-ptsEpsilon })
	prev := p.position
	p.step(true)
	wait("step forward across join", func() bool { return settled() && p.position >= 4-ptsEpsilon })
	t.Logf("step at splice %.6f -> %.6f", prev, p.position)
	if p.position-prev > 2*p.frameTolerance() {
		t.Fatal("skipped over frames")
	}
	seekTestBoundary(&v, markIn, 3.6)
	wait("trim joined start", settled)
	// Two 0.2 s cuts put source time 4.6 at 4.2 on the joined timeline.
	seekTestBoundary(&v, markOut, 4.2)
	wait("trim joined end", settled)
	want := []span{{3.6, 3.8}, {4, 4.2}, {4.4, 4.6}}
	parts := v.retained(v.clipRange.from, v.clipRange.to)
	if !slices.EqualFunc(parts, want, nearSpan) {
		t.Fatalf("export parts %v", parts)
	}
	p.toggle()
	wait("play joined sequence", func() bool { return !p.seek.active() && !p.paused && p.position < 3.75 })
	wait("pause after second join", func() bool { return settled() && p.atOut })
	elapsed, total := p.fragmentTime()
	if math.Abs(total-0.6) > ptsEpsilon || elapsed != total {
		t.Fatalf("timer %.9f/%.9f", elapsed, total)
	}
	t.Logf("played %v to %.6f, timer %.3f", parts, p.position, total)
	if tools, err := findMediaTools("."); err == nil {
		path := filepath.Join(t.TempDir(), "Склейка"+filepath.Ext(p.path))
		// Follow the real save-dialog response through the worker and UI.
		v.tools, v.choosing = tools, true
		v.handleFileChoice(fileChoice{save: true, name: path})
		job := v.job
		if job == nil || v.choosing {
			t.Fatalf("export did not start: %s", v.issue)
		}
		defer v.stopExport()
		wait("export joined sequence", func() bool {
			v.pollExport(time.Now())
			return v.job == nil
		})
		if v.issue != "" || job.percent.Load() != 100 || !strings.Contains(v.notice, filepath.Base(path)) {
			t.Fatalf("export at %d%%: %s %s", job.percent.Load(), v.issue, v.notice)
		}
		info := exportTool(t, tools.probe, "-select_streams", "V:0", "-count_frames", "-show_entries", "stream=avg_frame_rate,nb_read_frames:format=duration", "-of", "compact=p=0", path)
		t.Log("export", strings.TrimSpace(string(info)))
	}
	full := v.crop.rect
	cropped := full.Inset(2)
	v.crop.rect = cropped
	v.setMute(true)
	v.resetEdits()
	check(original)
	if p.joined || p.clipRange.from != 0 || math.Abs(p.clipRange.to-original) > ptsEpsilon {
		t.Fatal("reset kept the edit list or trim markers")
	}
	if v.crop.rect != full || v.mute || p.client.GetPropertyString("mute") != "no" {
		t.Fatal("reset kept the crop or muted audio")
	}
	v.undoEdit()
	check(original - 0.4)
	if v.crop.rect != cropped || !v.mute || p.client.GetPropertyString("mute") != "yes" {
		t.Fatal("undo reset lost crop or mute")
	}
	if !slices.EqualFunc(v.retained(v.clipRange.from, v.clipRange.to), want, nearSpan) {
		t.Fatal("undo reset lost parts")
	}
	v.undoEdit()
	wait("undo end trim", settled)
	v.undoEdit()
	wait("undo start trim", settled)
	v.undoEdit()
	check(original - 0.2)
	v.undoEdit()
	check(original)
}

func nearSpan(a, b span) bool {
	return math.Abs(a.from-b.from) < ptsEpsilon && math.Abs(a.to-b.to) < ptsEpsilon
}
