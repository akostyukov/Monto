package main

import (
	"fmt"
	"image"
	"image/color"
	"strconv"
	"strings"

	"gioui.org/f32"
	"gioui.org/font"
	"gioui.org/io/pointer"
	"gioui.org/io/semantic"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"gioui.org/unit"
	"gioui.org/widget/material"
)

const (
	background = 0x14161b
	panel      = 0x1b1e24
	surface    = 0x292d35
	line       = 0x343941
	primary    = 0xf2f4f8
	secondary  = 0xadb7c5
	accent     = 0x68e0c2
)

func rgb(hex uint32) color.NRGBA {
	return color.NRGBA{R: byte(hex >> 16), G: byte(hex >> 8), B: byte(hex), A: 255}
}

func fill(gtx layout.Context, r image.Rectangle, radius int, hex uint32) {
	if !r.Empty() {
		paint.FillShape(gtx.Ops, rgb(hex), clip.UniformRRect(r, radius).Op(gtx.Ops))
	}
}

func (v *editor) label(gtx layout.Context, r image.Rectangle, align layout.Direction, text string, size unit.Sp, hex uint32, bold bool) int {
	if r.Empty() {
		return 0
	}
	// Use a single alignment pass for labels, values and button captions.
	gtx.Constraints = layout.Constraints{Max: r.Size()}
	l := material.Label(v.theme, size, text)
	l.Color, l.MaxLines = rgb(hex), 1
	if bold {
		l.Font.Weight = font.Bold
	}
	record := op.Record(gtx.Ops)
	d := l.Layout(gtx)
	draw := record.Stop()
	at := r.Min
	at.Y += (r.Dy() - d.Size.Y) / 2
	switch align {
	case layout.Center:
		at.X += (r.Dx() - d.Size.X) / 2
	case layout.E:
		at.X += r.Dx() - d.Size.X
	}
	defer clip.Rect(r).Push(gtx.Ops).Pop()
	defer op.Offset(at).Push(gtx.Ops).Pop()
	draw.Add(gtx.Ops)
	return d.Size.X
}

func fpsText(fps float64) string {
	s := strconv.FormatFloat(fps, 'f', 3, 64)
	return strings.TrimRight(strings.TrimRight(s, "0"), ".") + " FPS"
}

type controlState struct {
	hovered, pressed, clicked bool
}

// A click belongs to the control only if both press and release are inside.
func (v *editor) control(gtx layout.Context, box image.Rectangle, enabled bool, cursor pointer.Cursor) controlState {
	if !enabled || !v.mouse.In(box) {
		return controlState{}
	}
	cursor.Add(gtx.Ops)
	inside := v.down.In(box)
	return controlState{hovered: true, pressed: v.pressed && inside, clicked: v.click && inside}
}

func (v *editor) button(gtx layout.Context, r image.Rectangle, caption string, enabled, main bool) bool {
	ink, bg := uint32(primary), uint32(surface)
	state := v.control(gtx, r, enabled, pointer.CursorPointer)
	if main {
		bg, ink = accent, background
	}
	switch {
	case !enabled:
		bg, ink = 0x23262c, 0x737b88
	case state.hovered:
		if main {
			bg = 0x8eefd7
		} else {
			bg = 0x3c434e
		}
		if state.pressed {
			bg, ink = 0x468f82, primary
		}
	}
	fill(gtx, r, gtx.Dp(6), bg)
	v.label(gtx, r, layout.Center, caption, 13, ink, main)
	return state.clicked
}

// Draw the two paths from assets/monto.svg at the current display scale.
func drawLogo(gtx layout.Context, header int) {
	size := gtx.Dp(28)
	scale := float32(size) / 128
	left, top := float32(gtx.Dp(14)), float32(header-size)/2
	pt := func(x, y float32) f32.Point { return f32.Pt(left+x*scale, top+y*scale) }
	var path clip.Path
	path.Begin(gtx.Ops)
	path.MoveTo(pt(10, 84))
	path.LineTo(pt(10, 24))
	path.CubeTo(pt(10, 8.6), pt(26.7, -1), pt(40, 6.7))
	path.LineTo(pt(101, 42))
	path.Close()
	paint.FillShape(gtx.Ops, rgb(accent), clip.Outline{Path: path.End()}.Op())

	path.Begin(gtx.Ops)
	path.MoveTo(pt(10, 92.5))
	path.LineTo(pt(107, 47.7))
	path.QuadTo(pt(108.5, 47), pt(110, 47.9))
	path.CubeTo(pt(123.3, 55.6), pt(123.3, 72.4), pt(110, 80.1))
	path.LineTo(pt(40, 121.3))
	path.CubeTo(pt(26.7, 129), pt(10, 119.4), pt(10, 104))
	path.Close()
	paint.FillShape(gtx.Ops, rgb(0x128777), clip.Outline{Path: path.End()}.Op())
}

func (v *editor) draw(gtx layout.Context, area, side image.Rectangle, header, footer int) {
	dp := gtx.Dp
	size := gtx.Constraints.Max
	width := size.X
	fill(gtx, image.Rectangle{Max: size}, 0, background)
	fill(gtx, image.Rect(0, 0, width, header), 0, panel)
	fill(gtx, image.Rect(0, header-1, width, header), 0, line)
	fill(gtx, image.Rect(side.Min.X-dp(16), header, width, footer), 0, panel)

	drawLogo(gtx, header)
	v.drawHeader(gtx, width, header)

	if v.video.Empty() {
		fill(gtx, area, dp(7), 0x0b0d12)
		mid := area.Min.Y + area.Dy()/2
		if v.loading {
			v.label(gtx, area, layout.Center, "Открываем запись…", 16, secondary, false)
		} else {
			v.label(gtx, image.Rect(area.Min.X, mid-dp(70), area.Max.X, mid-dp(28)),
				layout.Center, "Перетащи запись сюда", 21, primary, true)
			v.label(gtx, image.Rect(area.Min.X, mid-dp(26), area.Max.X, mid+dp(4)),
				layout.Center, inputFormatLabel, 14, secondary, false)
			x := area.Min.X + area.Dx()/2
			if v.button(gtx, image.Rect(x-dp(84), mid+dp(24), x+dp(84), mid+dp(66)),
				"Выбрать файл", !v.choosing, true) {
				v.browse()
			}
		}
	}
	if !v.video.Empty() {
		v.editBar(gtx, image.Rect(area.Min.X, area.Max.Y+dp(12), area.Max.X, area.Max.Y+dp(44)))
	}
	v.drawSide(gtx, side)
	v.transport(gtx, footer)
}

func (v *editor) drawSide(gtx layout.Context, side image.Rectangle) {
	dp := gtx.Dp
	x, y, end := side.Min.X, side.Min.Y, side.Max.X
	// At minimum window height, use part of the panel padding for the
	// audio row without shrinking the crop controls or time fields.
	gap, audioHeight := dp(8), dp(40)
	if side.Dy() < dp(392) {
		y -= dp(8)
		gap, audioHeight = dp(2), dp(28)
	}
	on := v.canEdit()
	v.label(gtx, image.Rect(x, y, end-dp(70), y+dp(30)), layout.W, "Обрезка кадра", 15, primary, true)
	if v.button(gtx, image.Rect(end-dp(64), y, end, y+dp(30)), "Сброс", on, false) {
		v.crop.reset(v.source)
	}
	cell := (side.Dx() - dp(10)) / 2
	r := v.crop.rect
	fields := []struct {
		title string
		value int
		edge  grip
		step  image.Point
	}{
		{"Слева", r.Min.X, left, image.Pt(1, 0)},
		{"Справа", v.crop.size.X - r.Max.X, right, image.Pt(-1, 0)},
		{"Сверху", r.Min.Y, top, image.Pt(0, 1)},
		{"Снизу", v.crop.size.Y - r.Max.Y, bottom, image.Pt(0, -1)},
	}
	for i, field := range fields {
		l := x + (i%2)*(cell+dp(10))
		t := y + dp(38) + (i/2)*dp(65)
		v.label(gtx, image.Rect(l, t, l+cell, t+dp(21)), layout.W, field.title, 12, secondary, false)
		box := image.Rect(l, t+dp(23), l+cell, t+dp(56))
		fill(gtx, box, dp(6), line)
		fill(gtx, box.Inset(1), dp(5), 0x23272e)
		sign := 0
		if v.nudge(gtx, image.Rect(l, box.Min.Y, l+dp(27), box.Max.Y), false, on && field.value > 0) {
			sign = -1
		}
		if v.nudge(gtx, image.Rect(l+cell-dp(27), box.Min.Y, l+cell, box.Max.Y), true, on) {
			sign = 1
		}
		if sign != 0 {
			v.crop.adjust(field.edge, r, field.step.Mul(sign))
		}
		v.label(gtx, box, layout.Center, strconv.Itoa(field.value), 14, primary, false)
	}
	result := "—"
	if !v.video.Empty() {
		result = fmt.Sprintf("%d × %d", v.crop.rect.Dx(), v.crop.rect.Dy())
	}
	v.label(gtx, image.Rect(x, y+dp(167), end, y+dp(194)), layout.W, "Итог, пикс.", 13, secondary, false)
	v.label(gtx, image.Rect(x, y+dp(167), end, y+dp(194)), layout.E, result, 15, accent, true)
	y = v.rangePanel(gtx, x, y+dp(203), end) + gap
	fill(gtx, image.Rect(x, y, end, y+1), 0, line)
	v.muteBox(gtx, image.Rect(x, y+1, end, y+audioHeight))
}

func (v *editor) nudge(gtx layout.Context, box image.Rectangle, plus, enabled bool) bool {
	state := v.control(gtx, box, enabled, pointer.CursorPointer)
	ink := uint32(secondary)
	if !enabled {
		ink = 0x656e7b
	} else if state.hovered {
		fill(gtx, box.Inset(1), gtx.Dp(5), line)
		ink = accent
	}
	x, y := (box.Min.X+box.Max.X)/2, (box.Min.Y+box.Max.Y)/2
	d, s := gtx.Dp(5), max(1, gtx.Dp(1))
	fill(gtx, image.Rect(x-d, y, x+d+s, y+s), 0, ink)
	if plus {
		fill(gtx, image.Rect(x, y-d, x+s, y+d+s), 0, ink)
	}
	return state.clicked
}

// Draw the transport symbols as vectors so they don't depend on emoji fonts.
func playTriangle(gtx layout.Context, base, tip, y, h int, ink uint32) {
	var path clip.Path
	path.Begin(gtx.Ops)
	path.MoveTo(f32.Pt(float32(base), float32(y-h)))
	path.LineTo(f32.Pt(float32(tip), float32(y)))
	path.LineTo(f32.Pt(float32(base), float32(y+h)))
	path.Close()
	paint.FillShape(gtx.Ops, rgb(ink), clip.Outline{Path: path.End()}.Op())
}

func (v *editor) transportButton(gtx layout.Context, x, y int, which marker) bool {
	dp := gtx.Dp
	r := dp(20)
	box := image.Rect(x-r, y-r, x+r, y+r)
	enabled := v.ready && !v.choosing && !v.emptyRange && (which == noMarker || v.duration > 0)
	defer clip.Rect(box).Push(gtx.Ops).Pop()
	semantic.Button.Add(gtx.Ops)
	semantic.EnabledOp(enabled).Add(gtx.Ops)
	state := v.control(gtx, box, enabled, pointer.CursorPointer)
	if which != noMarker {
		dir := 1
		label := "В конец фрагмента"
		if which == markIn {
			dir, label = -1, "В начало фрагмента"
		}
		semantic.LabelOp(label).Add(gtx.Ops)
		bg, ink := uint32(surface), uint32(primary)
		switch {
		case !enabled:
			bg, ink = 0x23262c, 0x676f7c
		case state.pressed:
			bg, ink = 0x285e57, accent
		case state.hovered:
			bg, ink = 0x3c434e, accent
		}
		fill(gtx, box.Inset(dp(2)), r-dp(2), bg)
		h := dp(6)
		playTriangle(gtx, x-dir*dp(7), x+dir*dp(3), y, h, ink)
		bar := x + dir*dp(6)
		fill(gtx, image.Rect(bar-dp(1), y-h, bar+dp(1), y+h), dp(1), ink)
		return state.clicked
	}
	bg := uint32(accent)
	if !enabled {
		bg = line
	} else if state.pressed {
		bg = 0x4abfa4
	} else if state.hovered {
		bg = 0x98f1d8
	}
	fill(gtx, box, r, bg)
	h := dp(7)
	if !v.paused && !v.ended {
		semantic.LabelOp("Пауза").Add(gtx.Ops)
		fill(gtx, image.Rect(x-dp(5), y-h, x-dp(2), y+h), 1, background)
		fill(gtx, image.Rect(x+dp(2), y-h, x+dp(5), y+h), 1, background)
	} else {
		semantic.LabelOp("Воспроизвести").Add(gtx.Ops)
		playTriangle(gtx, x-dp(5), x+dp(8), y, h, background)
	}
	return state.clicked
}

func (v *editor) transport(gtx layout.Context, y int) {
	dp := gtx.Dp
	size := gtx.Constraints.Max
	fill(gtx, image.Rect(0, y, size.X, size.Y), 0, panel)
	fill(gtx, image.Rect(0, y, size.X, y+1), 0, line)
	t := v.track
	cy := t.Min.Y + t.Dy()/2
	h := dp(2)
	fill(gtx, image.Rect(t.Min.X, cy-h, t.Max.X, cy+h), h, 0x414650)
	if v.ready && v.duration > 0 {
		x := v.timeX(v.shownTime())
		v.drawMarkers(gtx, cy, h)
		r := dp(6)
		if v.seek.dragging || v.mouse.In(t) {
			r = dp(8)
		}
		fill(gtx, image.Rect(x-r, cy-r, x+r, cy+r), r, primary)
	}
	y += dp(60)
	b := y + dp(40)
	center, spacing := size.X/2, dp(50)
	// Use the measured width of the bold timecode, including milliseconds.
	times := image.Rect(dp(16), y, center-spacing-dp(32), b)
	elapsed, total := v.fragmentTime()
	width := v.label(gtx, times, layout.W, clockText(elapsed), 13, primary, true)
	times.Min.X += width + dp(8)
	v.label(gtx, times, layout.W, "/   "+clockText(total), 13, secondary, false)
	if v.transportButton(gtx, center-spacing, (y+b)/2, markIn) {
		v.seekTo(v.clipRange.from, false)
	}
	if v.transportButton(gtx, center, (y+b)/2, noMarker) {
		v.toggle()
	}
	if v.transportButton(gtx, center+spacing, (y+b)/2, markOut) {
		v.seekTo(v.rangeEnd(), false)
	}
}
