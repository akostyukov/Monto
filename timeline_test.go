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
	if v.applyTime(markIn, "12.000") == "" || v.applyTime(markIn, "5") != "" || v.applyTime(markOut, "28") != "" {
		t.Fatal("incorrect source mapping")
	}
	check(span{5, 10}, span{15, 20}, span{25, 28})
	if v.sourceBoundary(markOut) != 28 || v.clipRange.to != 18 {
		t.Fatal("manual out point")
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
	v.resetTimeline()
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
	click := func(x, y int) {
		e := pointer.Event{Kind: pointer.Press, Source: pointer.Mouse, PointerID: 1, Buttons: pointer.ButtonPrimary, Position: f32.Pt(float32(x), float32(y))}
		q.Queue(e)
		frame()
		e.Kind, e.Buttons = pointer.Release, 0
		q.Queue(e)
		frame()
	}
	press := func(k key.Name, mods key.Modifiers) {
		q.Queue(key.Event{Name: k, Modifiers: mods, State: key.Press})
		frame()
	}
	frame()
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
	press(key.NameEscape, 0)
	press(key.NameDeleteForward, 0)
	if v.duration != 30 {
		t.Fatal("deleted while no selection")
	}
	click(740, 336)
	press(key.NameDeleteForward, 0)
	press("S", 0)
	press("Z", key.ModCtrl)
	if v.edit == nil || len(v.timeline.pieces) != 3 || v.duration != 30 {
		t.Fatal("editing time triggered a timeline shortcut")
	}
}
