package main

import (
	"image"
	"slices"
	"testing"
	"time"

	"gioui.org/f32"
	"gioui.org/io/input"
	"gioui.org/io/key"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/widget/material"
)

func timelineEditor() *editor {
	size := image.Pt(1920, 1080)
	p := &player{source: size, display: size, ready: true, paused: true, duration: 30, fps: 180}
	v := &editor{player: p, video: image.Rectangle{Max: size}, theme: material.NewTheme()}
	v.wholeVideo()
	return v
}

func TestTimelineMapping(t *testing.T) {
	v := timelineEditor()
	check := func(want ...span) {
		t.Helper()
		if got := v.retained(v.clipRange.from, v.clipRange.to); !slices.Equal(got, want) || spanDuration(want) != v.clipRange.to-v.clipRange.from {
			t.Fatalf("want %v, got %v, bounds %v", want, got, v.clipRange)
		}
	}
	for _, s := range []float64{10, 15, 20, 25} {
		v.seekTo(s, false)
		v.split()
		v.split()
	}
	if len(v.timeline.pieces) != 5 {
		t.Fatal("duplicate split", v.timeline.pieces)
	}
	check(span{0, 30})
	v.pickPiece(12)
	v.deletePiece()
	check(span{0, 10}, span{15, 30})
	if v.duration != 25 || v.sourceTime(10, markIn) != 15 || v.sourceTime(10, markOut) != 10 || v.shownTime() != 10 {
		t.Fatal("first join", v.timeline)
	}
	v.pickPiece(16)
	v.deletePiece()
	check(span{0, 10}, span{15, 20}, span{25, 30})
	if v.duration != 20 || v.sourceDuration() != 30 {
		t.Fatal("wrong edited duration")
	}
	seekTestBoundary(v, markIn, 5)
	seekTestBoundary(v, markOut, 18)
	check(span{5, 10}, span{15, 20}, span{25, 28})
	if v.sourceBoundary(markOut) != 28 || v.clipRange.to != 18 {
		t.Fatal("out marker mapped to the wrong source time")
	}
	v.seekTo(12, false)
	v.split()
	v.deletePiece()
	check(span{5, 10}, span{17, 20}, span{25, 28})
	v.undoEdit()
	v.undoEdit()
	check(span{5, 10}, span{15, 20}, span{25, 28})
	v.pickPiece(6)
	v.deletePiece()
	check(span{15, 20}, span{25, 28})
	v.pickPiece(v.rangeEnd())
	v.deletePiece()
	check(span{15, 20})
	v.pickPiece(v.clipRange.from)
	v.deletePiece()
	check(span{15, 20})
	if got := v.retained(0, v.duration); !slices.Equal(got, []span{{0, 5}, {15, 20}, {28, 30}}) {
		t.Fatal("deleted hidden material", got)
	}
	v.resetEdits()
	check(span{0, 30})
	v.undoEdit()
	check(span{15, 20})
	for len(v.timeline.undo) > 0 {
		v.undoEdit()
	}
	check(span{0, 30})
	if v.duration != 30 || v.clipRange.from != 0 || v.clipRange.to != 30 {
		t.Fatal("undo original")
	}
}

func TestResetEdits(t *testing.T) {
	for _, change := range []string{"crop", "mute", "trim", "split", "delete"} {
		t.Run(change, func(t *testing.T) {
			v := timelineEditor()
			v.crop.reset(v.source)
			switch change {
			case "crop":
				v.crop.rect.Min.X = 12
			case "mute":
				v.setMute(true)
			case "trim":
				v.clipRange.from = 1.75
			case "split", "delete":
				v.seekTo(12, false)
				v.split()
				if change == "delete" {
					v.deletePiece()
				}
			}
			before, crop, mute := v.snapshot(), v.crop, v.mute
			pieces := slices.Clone(v.timeline.pieces)
			v.resetEdits()
			if v.canReset() || v.clipRange != (fragment{to: 30}) || v.duration != 30 || v.mute ||
				v.crop.rect != (image.Rectangle{Max: v.source}) || len(v.timeline.pieces) != 0 {
				t.Fatal("reset did not restore the source")
			}
			// A new cut must not overwrite the pieces saved by reset.
			v.seekTo(4, false)
			v.split()
			v.undoEdit()
			v.undoEdit()
			if !v.canReset() || v.crop != crop || v.mute != mute || v.clipRange != before.bounds ||
				v.duration != before.duration || v.timeline.selected != before.selected ||
				!slices.Equal(v.timeline.pieces, pieces) {
				t.Fatal("undo reset lost the original edit")
			}
		})
	}
}

func TestTimelineControls(t *testing.T) {
	v := timelineEditor()
	var q input.Router
	gtx := layout.Context{Source: q.Source(), Ops: new(op.Ops), Now: time.Now(), Constraints: layout.Exact(image.Pt(820, 560))}
	frame := func() {
		gtx.Now = gtx.Now.Add(8 * time.Millisecond)
		gtx.Ops.Reset()
		v.seek.inFlight = true
		v.frame(gtx)
		q.Frame(gtx.Ops)
	}
	gesture := func(from, to image.Point) {
		e := pointer.Event{Kind: pointer.Press, Source: pointer.Mouse, PointerID: 1, Buttons: pointer.ButtonPrimary, Position: f32.Pt(float32(from.X), float32(from.Y))}
		q.Queue(e)
		frame()
		if from != to {
			for _, at := range []image.Point{from.Add(to.Sub(from).Div(2)), to} {
				e.Kind, e.Position = pointer.Move, f32.Pt(float32(at.X), float32(at.Y))
				q.Queue(e)
				frame()
			}
		}
		e.Kind, e.Buttons = pointer.Release, 0
		q.Queue(e)
		frame()
	}
	click := func(x, y int) {
		gesture(image.Pt(x, y), image.Pt(x, y))
	}
	press := func(k key.Name, mods key.Modifiers) {
		q.Queue(key.Event{Name: k, Modifiers: mods, State: key.Press})
		frame()
	}
	frame()
	if v.video.Min.X != (gtx.Constraints.Max.X-v.video.Dx())/2 || v.canReset() {
		t.Fatalf("expected centered, unedited preview, got %v", v.video)
	}
	cy := v.track.Min.Y + v.track.Dy()/2
	click(v.timeX(7.5), cy)
	press("S", 0)
	click(v.timeX(15), cy)
	click(70, 410)
	if len(v.timeline.pieces) != 3 {
		t.Fatalf("expected 3 pieces, got %v", v.timeline.pieces)
	}
	click(v.timeX(10), cy)
	if v.timeline.selected != 2 {
		t.Fatal("middle piece not selected", v.timeline.selected)
	}
	press(key.NameDeleteForward, 0)
	if v.duration != 22.5 || v.timeline.selected != 0 {
		t.Fatal("delete", v.duration)
	}
	press("Z", key.ModCtrl)
	if v.duration != 30 || v.timeline.selected != 2 {
		t.Fatal("undo", v.duration)
	}
	click(180, 410)
	if v.duration != 22.5 {
		t.Fatal("delete button")
	}
	click(330, 410)
	if v.duration != 30 {
		t.Fatal("undo button")
	}
	// A click on a handle is a no-op, a continuous drag is a single edit.
	handle := v.video.Min.Add(image.Pt(2, 2))
	original, n := v.crop.rect, len(v.timeline.undo)
	gesture(handle, handle)
	gesture(handle, handle.Add(image.Pt(36, 16)))
	changed := v.crop.rect
	if changed == original || len(v.timeline.undo) != n+1 {
		t.Fatal("wrong number of edits for one crop gesture")
	}
	click(610, 410)
	if !v.mute || len(v.timeline.undo) != n+2 {
		t.Fatal("mute missing from undo history")
	}
	v.seekTo(18, false)
	seek := v.seek
	press("Z", key.ModCtrl)
	if v.mute || v.crop.rect != changed || v.seek != seek || v.timeline.selected != 2 {
		t.Fatal("undo mute changed crop, playhead or selection")
	}
	click(330, 410)
	if v.crop.rect != original || v.seek != seek || v.timeline.selected != 2 || len(v.timeline.undo) != n {
		t.Fatal("undo crop changed playhead, selection or previous edits")
	}
	press(key.NameEscape, 0)
	press(key.NameDeleteForward, 0)
	if v.duration != 30 {
		t.Fatal("deleted while no selection")
	}
	click(610, 410)
	if !v.mute {
		t.Fatal("mute control missed")
	}
	v.crop.rect = v.crop.rect.Inset(20)
	v.clipRange = fragment{from: 2, to: 25}
	before, crop, history := v.clipRange, v.crop, len(v.timeline.undo)
	click(760, 410)
	if v.canReset() || v.mute || v.crop.rect != (image.Rectangle{Max: v.source}) ||
		v.clipRange != (fragment{to: 30}) || len(v.timeline.pieces) != 0 {
		t.Fatal("incomplete reset")
	}
	click(760, 410)
	if len(v.timeline.undo) != history+1 {
		t.Fatal("reset should add one undo step, even when clicked again")
	}
	press("Z", key.ModCtrl)
	if !v.mute || v.crop != crop || v.clipRange != before || len(v.timeline.pieces) != 3 {
		t.Fatal("undo reset lost edits")
	}
	click(460, 522)
	if v.seek.target != before.to || v.seek.resume {
		t.Fatal("jump to end")
	}
	click(360, 522)
	if v.seek.target != before.from || v.seek.resume {
		t.Fatal("jump to start")
	}
	click(410, 522)
	if !v.seek.resume || v.seek.target != before.from {
		t.Fatal("play from the selected start")
	}
	click(410, 522)
	if v.seek.resume {
		t.Fatal("pause should cancel pending playback")
	}
}
