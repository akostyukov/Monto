package main

import (
	"image"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	"gioui.org/layout"
)

func headlessPlayer(t *testing.T) *player {
	t.Helper()
	p, err := initPlayer([][2]string{
		{"vo", "null"}, {"ao", "null"}, {"config", "no"}, {"load-scripts", "no"},
		{"idle", "yes"}, {"keep-open", "yes"},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.close)
	return p
}

func openTestVideo(t *testing.T, path string) (*player, func(string, func() bool)) {
	t.Helper()
	if path == "" {
		t.Skip("MONTO_TEST_VIDEO is unset")
	}
	if _, err := os.Stat(path); os.IsNotExist(err) {
		t.Skip(err)
	} else if err != nil {
		t.Fatal(err)
	}
	p := headlessPlayer(t)
	wait := func(phase string, done func() bool) {
		t.Helper()
		for until := time.Now().Add(8 * time.Second); time.Now().Before(until); time.Sleep(4 * time.Millisecond) {
			now := time.Now()
			p.poll(now, p.osd.busy)
			p.processSeek(now)
			if p.issue != "" {
				t.Fatalf("%s: %s", phase, p.issue)
			}
			if done() {
				return
			}
		}
		t.Fatalf("%s timed out at %.6f s, paused=%t eof=%t seek %+v", phase, p.position, p.paused, p.ended, p.seek)
	}

	p.open(path)
	wait("play", func() bool { return p.ready && p.duration > 0 && p.position > 0 })
	p.setPaused(true)
	wait("pause", func() bool { return p.paused && p.client.GetPropertyString("pause") == "yes" })
	t.Logf("%v, %.3f FPS, duration %.3f s", p.source, p.fps, p.duration)
	return p, wait
}

func testPlaybackTools(t *testing.T) mediaTools {
	t.Helper()
	if _, err := os.Stat("libmpv-2.dll"); err != nil {
		t.Skip(err)
	}
	return testMediaTools(t)
}

func TestAudioOnlyRecording(t *testing.T) {
	tools := testPlaybackTools(t)
	dir := t.TempDir()
	video := filepath.Join(dir, "video.mov")
	exportTool(t, tools.ffmpeg, "-f", "lavfi", "-i", "testsrc2=s=160x96:r=30:d=1", "-c:v", "libx264", video)
	p, wait := openTestVideo(t, video)
	for _, ext := range []string{".mov", ".avi"} {
		audio := filepath.Join(dir, "audio"+ext)
		exportTool(t, tools.ffmpeg, "-f", "lavfi", "-i", "sine=r=48000:d=1", "-c:a", "pcm_s16le", audio)
		p.open(audio)
		for until := time.Now().Add(5 * time.Second); p.loading && time.Now().Before(until); time.Sleep(time.Millisecond) {
			p.poll(time.Now(), false)
		}
		if p.ready || p.loading || p.issue != "В файле нет видеодорожки" {
			t.Fatalf("audio-only %s: ready=%v loading=%v issue=%q", ext, p.ready, p.loading, p.issue)
		}
		p.open(video)
		wait("reopen video", func() bool { return p.ready && p.position > 0 && p.source == image.Pt(160, 96) })
	}
}

// Opt in with MONTO_TEST_VIDEO pointing to a local recording.
func TestHeadlessPlaybackDuringDrag(t *testing.T) {
	p, wait := openTestVideo(t, os.Getenv("MONTO_TEST_VIDEO"))
	v := editor{player: p, pressed: true, drag: top | left, video: image.Rectangle{Max: p.source}}
	v.crop.reset(p.source)
	v.anchor.crop = v.crop.rect
	// The full-frame outline is visible before a crop and after a reset.
	for _, x := range []int{0, 8, 24, 48, 0} {
		v.mouse = image.Pt(x, x)
		if x == 0 {
			v.crop.reset(p.source)
		} else {
			v.dragTo()
		}
		v.updateOverlay(layout.Context{})
		want := image.Rectangle{Min: v.mouse, Max: p.source}
		if !p.osd.busy || v.osd.requested.rect != want {
			t.Fatalf("expected overlay %v, got %v (pending=%t)", want, v.osd.requested.rect, p.osd.busy)
		}
		wait("overlay reply", func() bool { return !p.osd.busy })
		if p.osd.applied.rect != want {
			t.Fatalf("confirmed overlay %v, want %v", p.osd.applied.rect, want)
		}
	}

	track := image.Rect(0, 0, 1000, 24)
	p.seek.begin(p.position, p.duration, track, 413, 0, false)
	p.movePlayhead(413, track)
	first := time.Now()
	p.processSeek(first)
	if !p.seek.inFlight || p.seek.sent != first {
		t.Fatal("ordinary drag did not request the first preview immediately")
	}
	tol := max(0.002, 1.1/max(1, p.fps))
	landed := func() bool { return !p.seek.running && math.Abs(p.position-p.seek.target) <= tol }
	preview := func() bool { return !p.seek.dirty && !p.seek.inFlight && landed() }
	wait("preview before release", preview)
	if p.seek.sent != first {
		t.Fatal("ordinary drag required a second seek to reach the target")
	}
	t.Logf("held at %.6f s", p.position)
	// Simulate a move and release within one preview interval, regardless
	// of how long the decoder took to present the first frame.
	nextMove := first.Add(dragSeekInterval - time.Millisecond)
	p.movePlayhead(640, track)
	p.processSeek(nextMove)
	if !p.seek.dirty || p.seek.inFlight {
		t.Fatal("drag bypassed the preview throttle")
	}
	p.seek.release(nextMove)
	p.processSeek(nextMove)
	if p.seek.dirty || !p.seek.inFlight || p.seek.sent != nextMove {
		t.Fatal("release did not bypass the preview throttle")
	}
	wait("release", func() bool { return !p.seek.active() && p.paused && landed() })
	// A seek may report the requested fractional time between two frame
	// timestamps. Step once to start the round trip from an actual frame.
	at := p.position
	p.step(true)
	wait("first frame after seek", func() bool { return p.paused && p.position > at })
	start := p.position
	p.step(true)
	wait("forward", func() bool { return p.paused && p.position > start })
	next := p.position
	p.step(false)
	wait("back", func() bool { return p.paused && !p.seek.running && p.position < next })
	t.Logf("released at %.6f s, stepped %.6f → %.6f → %.6f s", at, start, next, p.position)
	if math.Abs(p.position-start) > 0.0005 {
		t.Errorf("back step did not return to %.6f s", start)
	}
	v.wholeVideo()
	v.drag = 0
	v.track = track
	v.clipRange.held = markIn
	v.previewBoundary()
	for _, x := range []int{124, 277, 148} {
		v.mouse = image.Pt(x, 0)
		v.dragTo()
		p.processSeek(time.Now())
		want := float64(x) * p.duration / float64(track.Dx())
		if !p.seek.dragging || math.Abs(v.clipRange.from-want) > 1e-8 || p.shownTime() != v.clipRange.from {
			t.Fatal("expected marker and time label at the cursor")
		}
		wait("marker preview", preview)
		t.Logf("held at %.3f, player %.3f", want, p.position)
	}
}

// Set an exact time on the joined clock, including intervals narrower than
// a pixel or a nominal frame, to exercise the decoder at the boundaries.
func seekTestBoundary(v *editor, which marker, at float64) {
	before := v.snapshot()
	if which == markIn {
		v.clipRange.from = at
	} else {
		v.clipRange.to = at
	}
	v.rememberBounds(before)
	v.seekTo(at, false)
}

func TestHeadlessPreviewRange(t *testing.T) {
	t.Run("recording", func(t *testing.T) {
		checkPreviewRange(t, os.Getenv("MONTO_TEST_VIDEO"), 3.719, 4.222)
	})
	for _, ext := range []string{".MOV", ".AVI"} {
		t.Run(ext[1:], func(t *testing.T) {
			tools := testPlaybackTools(t)
			path := filepath.Join(t.TempDir(), "Камера, 180 FPS #1"+ext)
			exportTool(t, tools.ffmpeg, "-f", "lavfi", "-i", "testsrc2=s=160x96:r=180:d=2",
				"-f", "lavfi", "-i", "sine=r=48000:d=2", "-c:v", "libx264", "-preset", "ultrafast", "-g", "180", "-c:a", "pcm_s16le", path)
			checkPreviewRange(t, path, 0.251, 0.75)
		})
	}
	t.Run("240fps", func(t *testing.T) {
		tools := testPlaybackTools(t)
		path := filepath.Join(t.TempDir(), "preview.mp4")
		exportTool(t, tools.ffmpeg, "-f", "lavfi", "-i", "testsrc2=s=160x96:r=240:d=2",
			"-f", "lavfi", "-i", "sine=r=48000:d=2", "-c:v", "libx264", "-preset", "ultrafast", "-g", "240", "-c:a", "aac", path)
		checkPreviewRange(t, path, 0.251, 0.75)
		t.Run("between frames", func(t *testing.T) {
			p, wait := openTestVideo(t, path)
			v := editor{player: p}
			v.wholeVideo()
			trim := func(which marker, at float64) {
				seekTestBoundary(&v, which, at)
				wait("trim between frames", func() bool { return p.paused && !p.seek.active() && !p.seek.running })
			}
			trim(markIn, 0.251)
			trim(markOut, 0.252)
			p.toggle()
			p.processSeek(time.Now())
			if !p.emptyRange || !p.paused || p.seek.active() {
				t.Fatal("empty selection should stay paused without retrying", p.position)
			}
			// Only the frame at 0.254166... belongs to the extended cut.
			trim(markOut, 0.255)
			if p.emptyRange || p.position < 0.251 || p.position >= 0.255 {
				t.Fatal("valid single frame was rejected", p.position)
			}
		})
	})
}

func checkPreviewRange(t *testing.T, path string, from, to float64) {
	p, wait := openTestVideo(t, path)
	if p.duration < to+0.1 || p.fps <= 0 {
		t.Skip("recording too short or missing FPS")
	}
	v := editor{player: p}
	v.wholeVideo()
	settled := func() bool { return !p.seek.active() && !p.seek.running && p.paused }
	seekTestBoundary(&v, markIn, from)
	wait("in point", settled)
	if p.position < from-ptsEpsilon || p.position > from+p.frameTolerance() {
		t.Fatalf("wrong frame at in point %.3f: %.9f", from, p.position)
	}
	seekTestBoundary(&v, markOut, to)
	wait("out point", settled)
	t.Logf("out %.9f, preview %.9f", to, p.position)
	if p.position >= to || to-p.position > 1/p.fps+0.001 {
		t.Fatalf("out point did not preview the last included frame: %.9f", p.position)
	}
	out := p.position
	p.step(true)
	if !p.paused || p.position != out {
		t.Fatal("stepped past the end")
	}
	for i := 0; i < 2; i++ {
		p.toggle()
		wait("restart from in point", func() bool {
			return !p.seek.active() && !p.paused && p.position >= from-1e-8 && p.position < from+0.1
		})
		t.Logf("play %d started at %.9f", i+1, p.position)
		wait("automatic pause", func() bool {
			if p.position < from-1e-8 || p.position >= to {
				t.Fatalf("played beyond [%.6f, %.6f) at %.9f", from, to, p.position)
			}
			return settled() && (p.ended || p.atOut)
		})
		t.Logf("paused at %.9f", p.position)
		if elapsed, total := p.fragmentTime(); elapsed != total || total != to-from {
			t.Fatalf("end timer %.9f / %.9f", elapsed, total)
		}
		if p.position < out-0.001 {
			t.Fatal("playback stopped early")
		}
	}
	p.seekTo(from, false)
	wait("in point", settled)
	if elapsed, total := p.fragmentTime(); elapsed != 0 || total != to-from {
		t.Fatalf("start timer %.9f / %.9f", elapsed, total)
	}
	first := p.position
	if first < from-1e-8 || first > from+1/p.fps+0.001 {
		t.Fatalf("invalid first frame %.9f", first)
	}
	p.step(false)
	wait("back at in point", settled)
	if math.Abs(p.position-first) > 1e-8 {
		t.Fatalf("back step moved from %.9f to %.9f", first, p.position)
	}
	p.step(true)
	wait("step inside", func() bool { return settled() && p.position > first })
	seekTestBoundary(&v, markOut, p.shownTime())
	wait("single frame", func() bool { return settled() && math.Abs(p.position-first) < 1e-8 })
	t.Logf("single frame [%.9f, %.9f) at %.9f", from, p.clipRange.to, p.position)
	v.wholeVideo()
	wait("reset", settled)
	p.toggle()
	wait("play past former out point", func() bool { return p.position > to+0.05 })

	// The generated videos have a keyframe at exactly 1 second. Moving the out
	// point there must leave the preceding frame visible.
	seekTestBoundary(&v, markOut, 1)
	wait("new out point", settled)
	if p.position >= 1 || p.position < 1-1/p.fps-0.001 {
		t.Fatalf("wrong frame before 1 s at %.9f", p.position)
	}
	last := p.position
	p.step(false)
	wait("step back from out point", func() bool { return settled() && p.position < last })
	p.step(true)
	wait("step to last frame", func() bool { return settled() && math.Abs(p.position-last) < 1e-8 })
	p.step(true)
	wait("stop after last frame", func() bool {
		if p.position >= 1 {
			t.Fatalf("step escaped forward to %.9f", p.position)
		}
		return settled() && (p.ended || p.atOut)
	})
	p.open(path)
	wait("reopen without limits", func() bool { return p.ready && p.position > 1.05 })
}
