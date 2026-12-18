package main

import (
	"errors"
	"image"
	"math"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	mpv "github.com/gen2brain/go-mpv"
)

func TestFailedOpenKeepsEdits(t *testing.T) {
	tools := testPlaybackTools(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "Запись.mp4")
	audio := filepath.Join(dir, "Звук.mov")
	broken := filepath.Join(dir, "Повреждённое.mkv")
	empty := filepath.Join(dir, "Без кадров.avi")
	cover := filepath.Join(dir, "Обложка.mp4")
	exportTool(t, tools.ffmpeg, "-f", "lavfi", "-i", "testsrc2=s=160x96:r=180:d=3",
		"-f", "lavfi", "-i", "sine=r=48000:d=3", "-c:v", "libx264", "-c:a", "aac", path)
	exportTool(t, tools.ffmpeg, "-f", "lavfi", "-i", "sine=r=48000:d=1", "-c:a", "pcm_s16le", audio)
	exportTool(t, tools.ffmpeg, "-f", "lavfi", "-i", "testsrc2=s=160x96:r=30:d=1", "-frames:v", "0", "-c:v", "mpeg4", empty)
	exportTool(t, tools.ffmpeg, "-f", "lavfi", "-i", "sine=r=48000:d=1",
		"-f", "lavfi", "-i", "color=s=160x96:d=0.04", "-map", "1:v", "-map", "0:a", "-frames:v", "1",
		"-c:v", "mjpeg", "-disposition:v", "attached_pic", "-c:a", "aac", cover)
	if err := os.WriteFile(broken, []byte{0x1a, 0x45, 0xdf, 0xa3}, 0600); err != nil {
		t.Fatal(err)
	}
	p, wait := openTestVideo(t, path)
	v := editor{player: p, video: image.Rectangle{Max: p.source}, mute: true}
	v.previewMute(true)
	v.wholeVideo()
	v.crop.reset(p.source)
	v.crop.rect = v.crop.rect.Inset(8)
	v.clipRange.from, v.clipRange.to = 0.1, 2.8
	p.seekTo(0.5, false)
	v.split()
	p.seekTo(1, false)
	v.split()
	v.pickPiece(0.75)
	v.deletePiece()
	settled := func() bool {
		return !v.loading && !v.reloading && !v.seek.active() && !v.seek.running && v.pendingOpen == ""
	}
	wait("prepare joined preview", settled)
	v.pickPiece(1.3)
	before, crop, parts := v.snapshot(), v.crop, slices.Clone(v.timeline.pieces)
	history := len(v.timeline.undo)
	poll := func() {
		t.Helper()
		for until := time.Now().Add(6 * time.Second); time.Now().Before(until); time.Sleep(3 * time.Millisecond) {
			now := time.Now()
			v.poll(now, false)
			v.processSeek(now)
			if settled() {
				return
			}
		}
		t.Fatalf("opening %q did not finish, issue %q, seek %+v", v.path, v.issue, v.seek)
	}
	for _, bad := range []string{broken, audio, empty, cover, path + ".tmp", path + ".avi"} {
		p.waitForEvent(func() {})
		v.open(bad)
		poll()
		if v.previous != nil || !v.ready || !v.joined || !v.paused || v.path != path || v.issue == "" ||
			v.clipRange != before.bounds || v.duration != before.duration || v.appliedEnd != v.clipRange.to ||
			v.timeline.selected != before.selected || len(v.timeline.undo) != history ||
			!slices.Equal(v.timeline.pieces, parts) || v.crop != crop || !v.mute || p.client.GetPropertyString("mute") != "yes" ||
			math.Abs(v.position-before.position) > v.frameTolerance() {
			t.Fatalf("lost edits after opening %s: %q, joined=%v, snapshot %+v, crop %+v", bad, v.issue, v.joined, v.snapshot(), v.crop)
		}
		v.poll(v.issueUntil.Add(time.Millisecond), false)
		if v.issue != "" {
			t.Fatal("error still hides the filename")
		}
	}
	v.undoEdit()
	wait("undo after failed open", settled)
	if v.joined || len(v.timeline.undo) != history-1 || v.duration != 3 {
		t.Fatal("undo history no longer usable")
	}
	v.open(audio)
	poll()
	if !v.ready || v.joined || v.path != path || v.issue == "" || v.crop != crop {
		t.Fatal("failed to restore a single source")
	}
	v.open(broken)
	v.open(path)
	poll()
	if !v.ready || v.path != path || v.issue != "" || v.previous != nil || v.mute ||
		len(v.timeline.undo) != 0 || len(v.timeline.pieces) != 0 || v.crop != (cropBox{}) ||
		p.client.GetPropertyString("mute") != "no" {
		t.Fatalf("new recording retained old edits: %+v, issue=%q", v.snapshot(), v.issue)
	}
}

func TestOverlayRetries(t *testing.T) {
	p := &player{}
	first := overlay{size: image.Pt(100, 100), rect: image.Rect(0, 0, 100, 100)}
	second := first
	second.rect = second.rect.Inset(10)
	p.osd.applied = first
	fail := &mpv.Event{ReplyUserdata: overlayReply, Error: errors.New("busy")}
	for attempt := 1; attempt <= overlayAttempts; attempt++ {
		if !p.osd.due(second, p.osd.retryAt) {
			t.Fatalf("skipped attempt %d", attempt)
		}
		p.osd.requested, p.osd.busy = second, true
		p.commandReply(fail)
		if p.osd.applied != first || p.osd.busy || p.osd.due(second, time.Time{}) {
			t.Fatalf("failed reply recorded as applied or retried immediately: %+v", p.osd)
		}
	}
	if p.osd.due(second, time.Now().Add(time.Hour)) || p.issue == "" {
		t.Fatal("permanent failure did not stop retries")
	}
	newer := second
	newer.rect.Min.X++
	if !p.osd.due(newer, time.Now()) {
		t.Fatal("new geometry was blocked by the previous failure")
	}
	p.osd.requested, p.osd.busy = newer, true
	p.commandReply(&mpv.Event{ReplyUserdata: overlayReply})
	if p.osd.due(newer, time.Now()) || p.osd.applied != newer || p.osd.failures != 0 {
		t.Fatal("successful reply not cached")
	}
}

func TestShortAndDelayedVideo(t *testing.T) {
	tools := testPlaybackTools(t)
	for _, ext := range []string{".avi", ".mov", ".mkv", ".mp4"} {
		t.Run(ext, func(t *testing.T) {
			dir := t.TempDir()
			in := filepath.Join(dir, "one"+ext)
			exportTool(t, tools.ffmpeg, "-f", "lavfi", "-i", "testsrc2=s=160x96:r=240:d=1", "-c:v", "libx264", "-bf", "0", "-frames:v", "1", in)
			p := headlessPlayer(t)
			check := func(path string) {
				t.Helper()
				p.open(path)
				for until := time.Now().Add(4 * time.Second); p.loading && time.Now().Before(until); time.Sleep(3 * time.Millisecond) {
					p.poll(time.Now(), false)
				}
				if !p.ready || p.source != image.Pt(160, 96) || p.issue != "" {
					t.Fatalf("cannot open %s: %v, %s", path, p.source, p.issue)
				}
			}
			check(in)
			if ext == ".avi" {
				return
			}
			later := filepath.Join(dir, "delayed"+ext)
			exportTool(t, tools.ffmpeg, "-itsoffset", "0.5", "-f", "lavfi", "-i", "testsrc2=s=160x96:r=60:d=1", "-f", "lavfi", "-i", "sine=r=48000:d=1.5", "-c:v", "libx264", "-fps_mode:v", "passthrough", "-c:a", "aac", later)
			check(later)
		})
	}
}
