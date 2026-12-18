package main

import (
	"image"
	"math"
	"testing"
	"time"

	"gioui.org/f32"
	"gioui.org/io/input"
	"gioui.org/io/key"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/unit"
	"gioui.org/widget/material"
)

func TestControlClick(t *testing.T) {
	gtx := layout.Context{Ops: new(op.Ops)}
	box := image.Rect(10, 10, 30, 30)
	inside, outside := image.Pt(15, 15), image.Pt(30, 15)
	for _, tc := range []struct {
		down, up      image.Point
		enabled, want bool
	}{
		{inside, inside, true, true},
		{inside, outside, true, false},
		{outside, inside, true, false},
		{inside, inside, false, false},
	} {
		v := editor{click: true, down: tc.down, mouse: tc.up}
		if got := v.control(gtx, box, tc.enabled, pointer.CursorPointer); got.clicked != tc.want {
			t.Errorf("click %+v: got %+v", tc, got)
		}
	}
}

// Exercise the real Gio router and editor frame, including a grab, a stale
// move, and frames with no mouse events between the press and the release.
func TestDragBeforeRelease(t *testing.T) {
	for _, control := range []string{"crop", "timeline"} {
		t.Run(control, func(t *testing.T) {
			var q input.Router
			gtx := layout.Context{
				Source: q.Source(), Ops: new(op.Ops), Now: time.Now(),
				Constraints: layout.Exact(image.Pt(1290, 900)),
				Metric:      unit.Metric{PxPerDp: 1.25, PxPerSp: 1.25},
			}
			size := image.Pt(2560, 1380)
			p := &player{ready: true, paused: true, source: size, display: size, duration: 25, position: 5}
			p.seek.inFlight = true // No decoder replies during the drag.
			var cursor image.Point
			available := true
			v := editor{player: p, theme: material.NewTheme(), cursor: func() (image.Point, bool) {
				return cursor, available
			}}
			frame := func() {
				t.Helper()
				gtx.Ops.Reset()
				gtx.Now = gtx.Now.Add(5 * time.Millisecond)
				v.frame(gtx)
				q.Frame(gtx.Ops)
				if at, wake := q.WakeupTime(); v.dragging() && (!wake || !at.IsZero()) {
					t.Fatal("no immediate redraw scheduled during drag")
				}
			}
			mouse := func(kind pointer.Kind, at image.Point) {
				ev := pointer.Event{Kind: kind, Source: pointer.Mouse, PointerID: 1, Position: f32.Pt(float32(at.X), float32(at.Y))}
				if kind != pointer.Release {
					ev.Buttons = pointer.ButtonPrimary
				}
				q.Queue(ev)
			}
			frame()
			down := v.video.Min.Add(image.Pt(3, 3))
			if control == "timeline" {
				down = image.Pt(v.timeX(p.position)+6, v.track.Min.Y+12)
			}
			check := func(delta image.Point) {
				t.Helper()
				if control == "crop" {
					if got := v.crop.projected(v.video).Min.Sub(v.video.Min); got != delta {
						t.Fatalf("corner moved %v, want %v", got, delta)
					}
				} else if want := 5 + float64(delta.X)*p.duration/float64(v.track.Dx()); math.Abs(v.shownTime()-want) > 1e-8 {
					t.Fatalf("thumb at %f s, want %f s", v.shownTime(), want)
				}
			}
			cursor = down
			mouse(pointer.Press, down)
			frame()
			check(image.Point{})
			for i, delta := range []image.Point{{1, 1}, {86, 45}, {370, 140}, {50, 25}} {
				if i == 2 {
					mouse(pointer.Move, cursor)
				}
				cursor = down.Add(delta)
				frame()
				if !v.dragging() {
					t.Fatal("lost capture before release")
				}
				check(delta)
			}
			// If Windows can't supply a sample, use the newest queued move.
			available = false
			for x := 51; x <= 100; x++ {
				mouse(pointer.Move, down.Add(image.Pt(x, 26)))
			}
			frame()
			check(image.Pt(100, 26))
			available = true
			end := image.Pt(61, 30)
			mouse(pointer.Release, down.Add(end))
			frame()
			cursor = down
			frame()
			check(end)
			if v.pressed || v.dragging() {
				t.Fatal("still dragging after release")
			}
		})
	}
}

func TestFrameHandlesAndMove(t *testing.T) {
	var b cropBox
	b.reset(image.Pt(2560, 1380))
	view := image.Rect(20, 130, 1092, 708)
	for _, test := range []struct {
		point    image.Point
		expected grip
	}{
		{image.Pt(39, 133), left | top}, // tip of the corner at 125% DPI
		{image.Pt(1090, 149), right | top},
		{image.Pt(39, 706), left | bottom},
		{image.Pt(1090, 690), right | bottom},
		{image.Pt(20, 300), left},
		{image.Pt(1090, 300), right},
		{image.Pt(555, 130), top},
		{image.Pt(555, 707), bottom},
		{image.Pt(555, 410), move},
	} {
		if got := b.hit(test.point, view, 13); got != test.expected {
			t.Errorf("%v: got grip %d, want %d", test.point, got, test.expected)
		}
	}
	b.adjust(left|top, b.rect, image.Pt(239, 150))
	b.adjust(right|bottom, b.rect, image.Pt(-501, -270))
	start := b.rect
	b.adjust(move, start, image.Pt(351, -234))
	if b.rect.Size() != image.Pt(1820, 960) || b.rect.Min != image.Pt(590, 0) {
		t.Fatal(b.rect)
	}
}

func TestFragmentMarkers(t *testing.T) {
	var q input.Router
	gtx := layout.Context{Source: q.Source(), Ops: new(op.Ops), Now: time.Now(), Constraints: layout.Exact(image.Pt(820, 560))}
	size := image.Pt(2560, 1380)
	p := &player{source: size, display: size, ready: true, paused: true, duration: 30, fps: 180}
	p.seek.inFlight = true
	v := editor{player: p, theme: material.NewTheme()}
	frame := func() {
		gtx.Ops.Reset()
		gtx.Now = gtx.Now.Add(5 * time.Millisecond)
		v.frame(gtx)
		q.Frame(gtx.Ops)
	}
	send := func(kind pointer.Kind, at image.Point) {
		e := pointer.Event{Source: pointer.Mouse, Kind: kind, PointerID: 1, Position: f32.Pt(float32(at.X), float32(at.Y))}
		if kind != pointer.Release {
			e.Buttons = pointer.ButtonPrimary
		}
		q.Queue(e)
		frame()
	}
	frame()
	if v.clipRange.from != 0 || v.clipRange.to != v.duration {
		t.Fatal("default range", v.clipRange)
	}
	for _, which := range []marker{markIn, markOut} {
		box := v.markerBox(gtx, which)
		cy := v.track.Min.Y + v.track.Dy()/2
		if box.Min.X < gtx.Dp(16) || box.Max.X > gtx.Constraints.Max.X-gtx.Dp(16) || box.Min.Y <= cy+gtx.Dp(8) {
			t.Fatalf("handle %v overlaps the playhead row or outer margins", box)
		}
		at := box.Min.Add(box.Size().Div(2))
		send(pointer.Press, at)
		if v.clipRange.held != which {
			t.Fatalf("missed handle %d", which)
		}
		sign := 1
		want := 7.5
		if which == markOut {
			sign, want = -1, 22.5
		}
		at.X += sign * v.track.Dx() / 4
		at.Y += 50
		send(pointer.Move, at)
		if v.shownTime() != want {
			t.Fatalf("preview at %v, want %v", v.shownTime(), want)
		}
		send(pointer.Release, at)
		if v.dragging() || v.clipRange.held != noMarker || v.click {
			t.Fatal("invalid release", v.clipRange)
		}
	}
	if v.clipRange.from != 7.5 || v.clipRange.to != 22.5 {
		t.Fatal(v.clipRange)
	}
	// Drag across both shaded regions. The playhead stops at the selection,
	// while the markers themselves must still be free to extend it.
	at := v.track.Min.Add(v.track.Size().Div(2))
	send(pointer.Press, at)
	if v.shownTime() != 15 {
		t.Fatal("cannot seek inside selection", v.shownTime())
	}
	at.X = v.track.Min.X
	send(pointer.Move, at)
	if v.shownTime() != 7.5 {
		t.Fatal("playhead escaped to the left", v.shownTime())
	}
	at.X = v.track.Max.X
	send(pointer.Release, at)
	if v.shownTime() != 22.5 {
		t.Fatal("playhead escaped to the right", v.shownTime())
	}
	v.toggle()
	if !p.seek.resume || v.shownTime() != 7.5 {
		t.Fatal("play during pending out-point seek should restart at in point")
	}
	box := v.markerBox(gtx, markIn)
	at = box.Min.Add(box.Size().Div(2))
	send(pointer.Press, at)
	at.X -= v.track.Dx() / 4
	send(pointer.Release, at)
	if v.clipRange.from != 0 || p.seek.resume {
		t.Fatal("cannot extend the selection", v.clipRange)
	}
	v.setBoundary(markIn, 30)
	if v.clipRange.from >= v.clipRange.to || v.clipRange.to != 22.5 {
		t.Fatal("handles crossed")
	}
	for _, m := range []marker{markIn, markOut} {
		box := v.markerBox(gtx, m)
		v.mouse = box.Min.Add(box.Size().Div(2))
		if v.markerAt(gtx) != m {
			t.Fatal("handle inaccessible for a one-frame clip", m)
		}
	}
	v.setBoundary(markIn, 3.717)
	v.setBoundary(markOut, 3.722)
	if v.clipRange.from != 3.717 || v.clipRange.to != 3.717+1/v.fps {
		t.Fatal("drag did not enforce a one-frame minimum", v.clipRange)
	}
	v.wholeVideo()
	if v.clipRange.from != 0 || v.clipRange.to != 30 {
		t.Fatal("reset failed")
	}
}

func TestPrecisionDrag(t *testing.T) {
	v := timelineEditor()
	var q input.Router
	gtx := layout.Context{Source: q.Source(), Ops: new(op.Ops), Now: time.Now(), Constraints: layout.Exact(image.Pt(820, 560))}
	frame := func() {
		gtx.Ops.Reset()
		gtx.Now = gtx.Now.Add(5 * time.Millisecond)
		v.seek.inFlight = true
		v.frame(gtx)
		q.Frame(gtx.Ops)
	}
	mouse := func(kind pointer.Kind, at image.Point, mods key.Modifiers) {
		e := pointer.Event{Source: pointer.Mouse, Kind: kind, PointerID: 1, Modifiers: mods, Position: f32.Pt(float32(at.X), float32(at.Y))}
		if kind != pointer.Release {
			e.Buttons = pointer.ButtonPrimary
		}
		q.Queue(e)
		frame()
	}
	frame()
	original := v.crop.rect
	at := v.video.Min.Add(image.Pt(2, 2))
	mouse(pointer.Press, at, key.ModShift)
	at = at.Add(image.Pt(4, 8))
	mouse(pointer.Move, at, key.ModShift)
	if v.crop.rect.Min != image.Pt(1, 2) {
		t.Fatal("fine movement must use source pixels", v.crop.rect)
	}
	q.Queue(key.Event{Name: key.NameShift, State: key.Release})
	frame()
	if v.anchor.fine || v.crop.rect.Min != image.Pt(1, 2) {
		t.Fatal("jump on Shift release", v.crop.rect)
	}
	at.X += 30
	mouse(pointer.Move, at, 0)
	before := v.crop.rect
	q.Queue(key.Event{Name: key.NameShift, State: key.Press, Modifiers: key.ModShift})
	frame()
	if !v.anchor.fine || before.Min.X <= 31 || v.crop.rect != before {
		t.Fatal("jump on Shift press", before, v.crop.rect)
	}
	at.X -= 4
	mouse(pointer.Release, at, key.ModShift)
	if v.crop.rect.Min.X != before.Min.X-1 || len(v.timeline.undo) != 1 {
		t.Fatal("changing drag speed split a single edit", v.crop.rect)
	}
	v.undoEdit()
	if v.crop.rect != original {
		t.Fatal("undo did not restore the initial frame")
	}

	for _, which := range []marker{markIn, markOut} {
		box := v.markerBox(gtx, which)
		at := box.Min.Add(box.Size().Div(2))
		mouse(pointer.Press, at, key.ModShift)
		dx, want := 4, 1/v.fps
		if which == markOut {
			dx, want = -4, v.duration-1/v.fps
		}
		at.X += dx
		mouse(pointer.Move, at, key.ModShift)
		if !v.anchor.fine || v.shownTime() != want || v.sourceBoundary(which) != want {
			t.Fatalf("marker %v: got %v, want %v", which, v.clipRange, want)
		}
		mouse(pointer.Release, at, key.ModShift)
	}

	// Even the outer half of the playhead at the right edge is draggable.
	v.wholeVideo()
	v.fps = 240
	v.seekTo(v.duration, false)
	v.timeline.pieces = []span{{0, 15}, {15, 30}}
	at = image.Pt(v.track.Max.X+4, v.track.Min.Y+12)
	mouse(pointer.Press, at, key.ModShift)
	at.X -= 4
	mouse(pointer.Move, at, key.ModShift)
	want := v.duration - 1/v.fps
	if !v.anchor.fine || v.shownTime() != want {
		t.Fatal("expected a single fine step from the end", v.shownTime())
	}
	q.Queue(key.Event{Name: key.NameShift, State: key.Release})
	frame()
	if v.anchor.fine || math.Abs(v.shownTime()-want) > ptsEpsilon {
		t.Fatal("jump after returning to normal speed", v.shownTime())
	}
	mouse(pointer.Release, at, 0)
	if v.timeline.selected != 0 {
		t.Fatal("fine drag unexpectedly selected a piece")
	}
}

func TestFileButton(t *testing.T) {
	v := timelineEditor()
	v.name = "sample.mkv"
	picked := make(chan struct{}, 1)
	v.pick = func() { picked <- struct{}{} }
	gtx := layout.Context{Ops: new(op.Ops), Now: time.Now()}
	click := func(x int) {
		gtx.Ops.Reset()
		v.down, v.mouse, v.click = image.Pt(64, 28), image.Pt(x, 28), true
		v.drawHeader(gtx, 820, 56)
	}
	click(310)
	if v.choosing {
		t.Fatal("the hover hint acted like a button")
	}
	v.job = &exportJob{}
	click(64)
	if v.choosing {
		t.Fatal("opened another file during export")
	}
	v.job = nil
	click(64)
	select {
	case <-picked:
	case <-time.After(time.Second):
		t.Fatal("clicking the filename did not open the picker")
	}
}

func TestCropTracksPointer(t *testing.T) {
	var b cropBox
	b.reset(image.Pt(2560, 1380))
	view := image.Rect(20, 130, 1092, 708)
	start := b.rect
	for i := 0; i <= 500; i++ {
		delta := image.Pt(i, i/2)
		b.adjust(left|top, start, scalePoint(delta, view.Size(), b.size))
		if got := b.projected(view).Min; got != view.Min.Add(delta) {
			t.Fatalf("moved %v, got %v", delta, got)
		}
	}
}

func TestSeekHoldsRequestedTime(t *testing.T) {
	now := time.Now()
	p := player{duration: 30, position: 6, ready: true, paused: true, fps: 180}
	track := image.Rect(20, 100, 1020, 124)
	p.seek.begin(p.position, p.duration, track, 226, 8, false)
	p.movePlayhead(226, track)
	if p.shownTime() != 6 {
		t.Fatal("thumb jumped at press")
	}
	p.movePlayhead(726, track)
	p.seek.release(now)
	p.seek.dirty = false // mpv accepted the request but still shows the previous frame.
	p.processSeek(now)
	if p.shownTime() != 21 || !p.seek.active() {
		t.Fatal("thumb jumped back to old position")
	}
	p.position = 20.998
	p.processSeek(now)
	if p.seek.active() || p.shownTime() != p.position {
		t.Fatal("thumb did not return to player clock")
	}
}

func TestFragmentTime(t *testing.T) {
	p := &player{duration: 30.079, position: 8.123, paused: true}
	v := editor{player: p}
	check := func(want string) {
		t.Helper()
		elapsed, total := p.fragmentTime()
		if got := clockText(elapsed) + " / " + clockText(total); got != want {
			t.Fatalf("timer %q, want %q", got, want)
		}
	}
	check("00:00:08.123 / 00:00:30.079")
	v.wholeVideo()
	v.setBoundary(markIn, 3.719)
	v.setBoundary(markOut, 14.222)
	check("00:00:04.404 / 00:00:10.503")
	if v.shownTime() != 8.123 {
		t.Fatal("the playhead must stay on the source timeline")
	}
	p.seekTo(v.clipRange.to, false)
	check("00:00:10.503 / 00:00:10.503")
	p.position = 14.217
	p.finishSeek()
	check("00:00:10.503 / 00:00:10.503")
	p.seekTo(v.clipRange.from, false)
	check("00:00:00.000 / 00:00:10.503")
	p.position = 3.722
	p.finishSeek()
	check("00:00:00.000 / 00:00:10.503")
	p.position = 3.728
	check("00:00:00.009 / 00:00:10.503")
	v.wholeVideo()
	check("00:00:03.728 / 00:00:30.079")
}

func TestFPSLabel(t *testing.T) {
	for fps, want := range map[float64]string{180.00001: "180 FPS", 239.999999: "240 FPS", 59.94: "59.94 FPS"} {
		if got := fpsText(fps); got != want {
			t.Errorf("%v: %q, want %q", fps, got, want)
		}
	}
}
