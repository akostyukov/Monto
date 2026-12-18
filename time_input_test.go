package main

import (
	"image"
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

func TestParseClock(t *testing.T) {
	for s, want := range map[string]float64{
		"00:00:00.001": 0.001, "01:02:03.456": 3723.456, "3:07,12": 187.12,
		"0,7": 0.7, " 8.125 ": 8.125, "1:00": 60, "89": 89, "127:59:59.999": 460799.999,
	} {
		if got, ok := parseClock(s); !ok || got != want {
			t.Errorf("%q = %f, %v, want %f", s, got, ok, want)
		}
	}
	for _, s := range []string{"", "-5", "1.1234", "1,5.1", "1:60", "1:61:01", "1::20", "3.", "foo", "0:0:1:0", "1e3"} {
		if _, ok := parseClock(s); ok {
			t.Errorf("accepted %q", s)
		}
	}
}

func TestManualTimePrecision(t *testing.T) {
	p := &player{duration: 30.07961, ready: true, paused: true, clipRange: fragment{from: 3.720833333, to: 14.2}}
	v := editor{player: p}
	before := v.clipRange
	if err := v.applyTime(markIn, "00:00:03.721"); err != "" || v.clipRange != before || p.seek.active() {
		t.Fatal("rewrote precise timestamp on unchanged input", err, v.clipRange)
	}
	if err := v.applyTime(markOut, "30.080"); err != "" || v.clipRange.to != v.duration {
		t.Fatal("rounded end did not restore full duration", err, v.clipRange)
	}
	before = v.clipRange
	for _, tc := range []struct {
		m     marker
		input string
	}{{markOut, "3.500"}, {markOut, "30.081"}, {markIn, "31"}, {markIn, "bad"}} {
		if err := v.applyTime(tc.m, tc.input); err == "" || v.clipRange != before {
			t.Errorf("invalid input changed selection: %q, %+v", tc.input, v.clipRange)
		}
	}
}

// Route real focus, pointer and edit events through Gio at the minimum window size.
func TestTimeFieldsAndTransport(t *testing.T) {
	var q input.Router
	gtx := layout.Context{Source: q.Source(), Ops: new(op.Ops), Now: time.Now(), Constraints: layout.Exact(image.Pt(820, 560))}
	size := image.Pt(2560, 1380)
	p := &player{source: size, display: size, ready: true, paused: true, duration: 30.079, fps: 180}
	p.seek.inFlight = true
	v := editor{player: p, theme: material.NewTheme()}
	frame := func() {
		gtx.Now = gtx.Now.Add(10 * time.Millisecond)
		gtx.Ops.Reset()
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
		frame()
	}
	press := func(k key.Name) {
		q.Queue(key.Event{Name: k, State: key.Press})
		frame()
		frame()
	}
	replace := func(m marker, s string) {
		t.Helper()
		if v.edit == nil || v.edit.which != m || !gtx.Focused(&v.edit.field) {
			t.Fatalf("missing focus on %d", m)
		}
		q.Queue(key.EditEvent{Range: key.Range{End: v.edit.field.Len()}, Text: s})
		frame()
		if v.edit.field.Text() != s {
			t.Fatalf("edit got %q, want %q", v.edit.field.Text(), s)
		}
	}
	frame()
	click(740, 336)
	if v.edit == nil || v.edit.field.SelectedText() != "00:00:00.000" {
		t.Fatal("first click should select the entire time")
	}
	press(key.NameLeftArrow)
	if v.edit.field.SelectionLen() != 0 || p.seek.active() {
		t.Fatal("arrow should move the text caret only")
	}
	replace(markIn, "3,719")
	press(key.NameTab)
	if v.clipRange.from != 3.719 || p.seek.target != 3.719 {
		t.Fatal("start not applied", v.clipRange, p.seek.target)
	}
	replace(markOut, "2.000")
	press(key.NameReturn)
	if v.edit == nil || v.edit.problem == "" || v.clipRange.to != p.duration {
		t.Fatal("bad range accepted")
	}
	replace(markOut, "00:00:14.222")
	press(key.NameReturn)
	if v.edit != nil || v.clipRange.to != 14.222 || p.seek.target != 14.222 {
		t.Fatal("end not applied", v.clipRange, p.seek.target)
	}
	click(740, 336)
	replace(markIn, "6")
	press(key.NameEscape)
	if v.edit != nil || v.clipRange.from != 3.719 {
		t.Fatal("escape did not cancel")
	}
	click(740, 336)
	replace(markIn, "5.012")
	click(460, 522)
	if v.edit != nil || v.clipRange.from != 5.012 || p.seek.target != 14.222 || p.seek.resume {
		t.Fatal("blur and jump to end", v.clipRange, p.seek.target)
	}
	click(360, 522)
	if p.seek.target != 5.012 || v.clipRange.to != 14.222 || p.seek.resume {
		t.Fatal("jump to start", v.clipRange, p.seek.target)
	}
	click(410, 522)
	if !p.seek.resume || p.seek.target != 5.012 {
		t.Fatal("play from the selected start")
	}
	click(410, 522)
	if p.seek.resume {
		t.Fatal("pause should cancel pending playback")
	}
	click(740, 336)
	replace(markIn, "29")
	click(460, 522)
	if v.edit != nil || v.notice == "" || v.clipRange.from != 5.012 || p.seek.target != 5.012 {
		t.Fatal("invalid draft changed the selection or triggered the end button")
	}
}
