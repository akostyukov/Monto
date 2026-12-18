package main

import (
	"image"
	"math"
	"strconv"
	"strings"
	"time"

	"gioui.org/io/key"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/text"
	"gioui.org/widget"
	"gioui.org/widget/material"
)

// A draft is separate from the selection until the user accepts it.
type timeEdit struct {
	which   marker
	box     image.Rectangle
	field   widget.Editor
	problem string
}

// Parse H:MM:SS, M:SS or seconds with up to three fractional digits.
func parseClock(input string) (float64, bool) {
	input = strings.ReplaceAll(strings.TrimSpace(input), ",", ".")
	whole, fraction, decimal := strings.Cut(input, ".")
	if decimal && (len(fraction) == 0 || len(fraction) > 3) {
		return 0, false
	}
	ms, err := strconv.ParseUint((fraction + "000")[:3], 10, 16)
	parts := strings.Split(whole, ":")
	if err != nil || len(parts) > 3 {
		return 0, false
	}
	var seconds uint64
	for i, part := range parts {
		n, err := strconv.ParseUint(part, 10, 32)
		if err != nil || i > 0 && (len(part) > 2 || n >= 60) {
			return 0, false
		}
		seconds = seconds*60 + n
	}
	return float64(seconds*1000+ms) / 1000, true
}

func (f fragment) boundary(which marker) float64 {
	if which == markIn {
		return f.from
	}
	return f.to
}

func (v *editor) applyTime(which marker, input string) string {
	t, ok := parseClock(input)
	if !ok {
		return "Формат ЧЧ:ММ:СС.ммм"
	}
	// A displayed millisecond can represent a fractional source timestamp.
	// Opening and accepting the field must preserve that exact timestamp.
	if t == math.Round(v.sourceBoundary(which)*1000)/1000 {
		return ""
	}
	if which == markOut && t == math.Round(v.sourceDuration()*1000)/1000 {
		t = v.sourceDuration()
	}
	if t > v.sourceDuration() {
		return "Время за пределами видео"
	}
	t, ok = v.joinedTime(t, which)
	if !ok {
		return "Это время уже вырезано"
	}
	if which == markIn && t >= v.clipRange.to || which == markOut && t <= v.clipRange.from {
		return "Начало должно быть до конца"
	}
	before := v.snapshot()
	if which == markIn {
		v.clipRange.from = t
	} else {
		v.clipRange.to = t
	}
	v.rememberBounds(before)
	v.seekTo(t, false)
	return ""
}

func (v *editor) startTimeEdit(gtx layout.Context, which marker) {
	d := &timeEdit{which: which}
	d.field.SingleLine, d.field.Submit = true, true
	d.field.Alignment = text.Middle
	d.field.SetText(clockText(v.sourceBoundary(which)))
	d.field.SetCaret(d.field.Len(), 0)
	v.edit = d
	gtx.Execute(key.FocusCmd{Tag: &d.field})
}

func (v *editor) finishTimeEdit(gtx layout.Context, accept bool) bool {
	d := v.edit
	if accept {
		d.problem = v.applyTime(d.which, d.field.Text())
		if d.problem != "" {
			return false
		}
	}
	v.edit = nil
	gtx.Execute(key.FocusCmd{})
	return true
}

// Let the field handle its own selection. Other controls must see a
// committed time, and an invalid draft must not trigger the clicked action.
func (v *editor) commitTimeOnPress(gtx layout.Context) bool {
	d := v.edit
	if d == nil {
		return true
	}
	if v.mouse.In(d.box) {
		return false
	}
	if v.finishTimeEdit(gtx, true) {
		return true
	}
	v.notice = d.problem + " · Время не изменено"
	v.noticeUntil = gtx.Now.Add(3 * time.Second)
	v.finishTimeEdit(gtx, false)
	return false
}

func (v *editor) updateTimeEdit(gtx layout.Context) {
	d := v.edit
	if d == nil {
		return
	}
	if !v.canEdit() {
		v.finishTimeEdit(gtx, false)
		return
	}
	for {
		ev, ok := d.field.Update(gtx)
		if !ok {
			break
		}
		switch ev.(type) {
		case widget.SubmitEvent:
			v.finishTimeEdit(gtx, true)
			return
		case widget.ChangeEvent:
			d.problem = ""
		}
	}
}

func (v *editor) timeField(gtx layout.Context, which marker, box image.Rectangle, enabled bool) {
	state := v.control(gtx, box, enabled, pointer.CursorText)
	if state.clicked {
		v.startTimeEdit(gtx, which)
	}
	d := v.edit
	active := d != nil && d.which == which
	border, ink := uint32(line), uint32(primary)
	switch {
	case active && d.problem != "":
		border = 0xffb49a
	case active || v.clipRange.held == which:
		border, ink = accent, accent
	case state.hovered:
		border = secondary
	case !enabled:
		ink = secondary
	}
	fill(gtx, box, gtx.Dp(6), border)
	fill(gtx, box.Inset(max(1, gtx.Dp(1))), gtx.Dp(5), background)
	if !active {
		s := "—"
		if v.ready && v.duration > 0 {
			s = clockText(v.sourceBoundary(which))
		}
		v.label(gtx, box, layout.Center, s, 13, ink, false)
		return
	}
	d.box = box
	style := material.Editor(v.theme, &d.field, "")
	style.TextSize, style.Color, style.SelectionColor = 13, rgb(primary), rgb(0x285e57)
	defer op.Offset(box.Min).Push(gtx.Ops).Pop()
	gtx.Constraints = layout.Exact(box.Size())
	layout.Center.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		gtx.Constraints.Min.X = gtx.Constraints.Max.X - gtx.Dp(8)
		gtx.Constraints.Max.X = gtx.Constraints.Min.X
		return style.Layout(gtx)
	})
}
