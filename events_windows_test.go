package main

import (
	"image"
	"math"
	"path/filepath"
	"testing"
	"time"
)

func TestFrameDeadlines(t *testing.T) {
	now := time.Now()
	v := editor{player: &player{ready: true, paused: true}}
	check := func(want time.Time) {
		t.Helper()
		if got := v.nextFrame(now); !got.Equal(want) {
			t.Fatalf("next frame %v, want %v", got, want)
		}
	}
	check(time.Time{})
	v.job = &exportJob{}
	check(time.Time{})
	v.job = nil
	v.notice, v.noticeUntil = "Готово", now.Add(6*time.Second)
	check(v.noticeUntil)
	v.issue, v.issueUntil = "Ошибка", now.Add(5*time.Second)
	check(v.issueUntil)
	v.nextMetadata = now.Add(500 * time.Millisecond)
	check(v.nextMetadata)
	v.osd.retryAt = now.Add(100 * time.Millisecond)
	check(v.osd.retryAt)
	v.paused = false
	check(now.Add(time.Second / 30))
	v.seek.settling = true
	check(now.Add(5 * time.Millisecond))
	v.paused, v.reloading = true, true
	check(v.issueUntil)
	v.issue, v.noticeUntil = "", now
	check(time.Time{})
}

func TestIdlePlayback(t *testing.T) {
	tools := testPlaybackTools(t)
	path := filepath.Join(t.TempDir(), "Шаг.mp4")
	exportTool(t, tools.ffmpeg, "-f", "lavfi", "-i", "testsrc2=s=160x96:r=240:d=2",
		"-c:v", "libx264", "-g", "120", path)
	p, wait := openTestVideo(t, path)
	v := editor{player: p, video: image.Rectangle{Max: p.source}}
	v.wholeVideo()
	p.seekTo(0.5, false)
	wait("pause on known frame", func() bool {
		return p.paused && !p.seek.active() && !p.seek.running && p.nextMetadata.IsZero()
	})
	invalidate := make(chan struct{}, 1)
	wake := func() {
		select {
		case invalidate <- struct{}{}:
		default:
		}
	}
	// Only process events when notified. In particular, do not poll a
	// paused player on a fallback timer: a lost wakeup must fail the test.
	until := func(reason string, done func() bool) {
		t.Helper()
		timeout := time.NewTimer(5 * time.Second)
		defer timeout.Stop()
		for {
			p.waitForEvent(wake)
			p.waitForEvent(wake) // repeated window paints share the same waiter
			select {
			case <-invalidate:
				now := time.Now()
				v.poll(now, false)
				v.processSeek(now)
				if v.issue != "" {
					t.Fatalf("%s: %s", reason, v.issue)
				}
				if done != nil && done() {
					return
				}
			case <-time.After(150 * time.Millisecond):
				if done == nil {
					if !v.nextFrame(time.Now()).IsZero() {
						t.Fatalf("idle player scheduled a redraw: %v", v.nextFrame(time.Now()))
					}
					return
				}
			case <-timeout.C:
				t.Fatalf("%s: missed event at %.6f", reason, p.position)
			}
		}
	}
	until("idle", nil)
	pos := p.position
	for range 4 {
		p.step(true)
		until("step forward", func() bool { return p.paused && p.position > pos })
		p.step(false)
		until("step back", func() bool {
			return p.paused && !p.seek.running && math.Abs(p.position-pos) < 1e-6
		})
	}
	until("idle after steps", nil)
	v.open(path)
	until("replace recording while waiting", func() bool {
		return v.ready && v.duration > 0 && v.source == image.Pt(160, 96) && v.fps == 240
	})
	p.setPaused(true)
	until("idle before shutdown", nil)
	// Cleanup closes the client with an outstanding blocking WaitEvent.
}

func TestExportNotifiesWindow(t *testing.T) {
	tools := testMediaTools(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "in.mp4")
	exportTool(t, tools.ffmpeg, "-f", "lavfi", "-i", "testsrc2=s=160x96:r=180:d=2", "-c:v", "libx264", path)
	full := image.Rect(0, 0, 160, 96)
	v := editor{tools: tools, video: full, player: &player{path: path, source: full.Size(), duration: 2,
		ready: true, paused: true, clipRange: fragment{from: 0.25, to: 1}}}
	v.crop.reset(v.source)
	updates := make(chan struct{}, 1)
	v.invalidate = func() {
		select {
		case updates <- struct{}{}:
		default:
		}
	}
	v.startExport(filepath.Join(dir, "out.mp4"))
	defer v.stopExport()
	timeout := time.NewTimer(10 * time.Second)
	defer timeout.Stop()
	for v.job != nil {
		select {
		case <-updates:
			v.pollExport(time.Now())
		case <-timeout.C:
			t.Fatal("export did not wake the window")
		}
	}
	if v.notice == "" || v.issue != "" {
		t.Fatalf("notice %q, issue %q", v.notice, v.issue)
	}
}
