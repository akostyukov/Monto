package main

import (
	"fmt"
	"image"

	"gioui.org/f32"
	"gioui.org/io/pointer"
	"gioui.org/io/semantic"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
)

func (v *editor) drawHeader(gtx layout.Context, width, height int) {
	dp := gtx.Dp
	info := image.Rect(dp(50), 0, width-dp(16), height)
	if !v.video.Empty() {
		if v.fps > 0 {
			info.Max.X -= v.label(gtx, info, layout.E, "·   "+fpsText(v.fps), 13, secondary, false) + dp(12)
		}
		size := v.crop.rect.Size()
		ink := uint32(secondary)
		if size != v.source {
			ink = accent
		}
		info.Max.X -= v.label(gtx, info, layout.E, fmt.Sprintf("%d × %d", size.X, size.Y), 13, ink, false) + dp(16)
	}
	switch {
	case v.issue != "":
		v.label(gtx, info, layout.W, v.issue, 13, 0xffb49a, false)
	case v.emptyRange:
		v.label(gtx, info, layout.W, "В этом интервале нет кадров", 13, 0xffb49a, false)
	case v.name == "":
		v.label(gtx, info, layout.W, appName, 14, primary, false)
	default:
		v.fileButton(gtx, info)
	}
}

func (v *editor) fileButton(gtx layout.Context, info image.Rectangle) {
	const hint = "Открыть другое видео · Ctrl+O"
	dp := gtx.Dp
	// Reserve space for the hint within the header, clear of the native video.
	text := info
	text.Max.X -= dp(242)
	record := op.Record(gtx.Ops)
	width := v.label(gtx, text, layout.W, v.name, 14, primary, false)
	name := record.Stop()
	x, y := info.Min.X+width+dp(14), info.Dy()/2
	box := image.Rect(info.Min.X-dp(6), dp(10), x+dp(14), info.Max.Y-dp(10))
	enabled := v.canEdit() && !v.dragging()
	state := v.control(gtx, box, enabled, pointer.CursorPointer)
	ink := uint32(secondary)
	if state.hovered {
		ink = accent
		fill(gtx, box, dp(6), surface)
		info.Min.X = box.Max.X + dp(12)
		v.label(gtx, info, layout.W, hint, 12, secondary, false)
	}
	defer clip.Rect(box).Push(gtx.Ops).Pop()
	semantic.Button.Add(gtx.Ops)
	semantic.EnabledOp(enabled).Add(gtx.Ops)
	semantic.LabelOp(hint).Add(gtx.Ops)
	name.Add(gtx.Ops)
	var arrow clip.Path
	arrow.Begin(gtx.Ops)
	arrow.MoveTo(f32.Pt(float32(x-dp(4)), float32(y-dp(2))))
	arrow.LineTo(f32.Pt(float32(x), float32(y+dp(2))))
	arrow.LineTo(f32.Pt(float32(x+dp(4)), float32(y-dp(2))))
	paint.FillShape(gtx.Ops, rgb(ink), clip.Stroke{Path: arrow.End(), Width: float32(dp(2))}.Op())
	if state.clicked {
		v.browse()
	}
}

func (v *editor) drawMarkers(gtx layout.Context, cy, h int) {
	dp := gtx.Dp
	f := v.clipRange
	from, to := v.timeX(f.from), v.timeX(f.to)
	fill(gtx, image.Rect(from, cy-h, max(from+1, to), cy+h), h, accent)
	v.drawPieces(gtx, cy)
	hover := v.markerAt(gtx)
	for _, m := range []marker{markIn, markOut} {
		b := v.markerBox(gtx, m)
		x := b.Max.X
		if m == markOut {
			x = b.Min.X
		}
		ink := uint32(accent)
		if hover == m || f.held == m {
			ink = 0xadffeb
		}
		fill(gtx, image.Rect(x-dp(1), cy-h, x+dp(1), b.Max.Y-dp(2)), 0, ink)
		fill(gtx, b, dp(3), ink)
		center := b.Min.X + b.Dx()/2
		fill(gtx, image.Rect(center-dp(1), b.Min.Y+dp(5), center+dp(1), b.Max.Y-dp(5)), dp(1), background)
	}
	if f.held != noMarker {
		// Keep the selected timestamp visible while the decoder catches up.
		x, caption := from, "С "+clockText(v.sourceBoundary(markIn))
		if f.held == markOut {
			x, caption = to, "До "+clockText(v.sourceBoundary(markOut))
		}
		w := dp(140)
		gap := dp(20)
		left := x + gap
		if to-from < w+2*gap {
			// A short range must leave both handles visible.
			left = to + gap
			if left+w > v.track.Max.X {
				left = from - gap - w
			}
		} else if left+w > v.track.Max.X {
			left = x - gap - w
		}
		box := image.Rect(left, cy+dp(9), left+w, cy+dp(33))
		fill(gtx, box, dp(5), accent)
		v.label(gtx, box, layout.Center, caption, 12, background, true)
	}
}

func (v *editor) muteBox(gtx layout.Context, box image.Rectangle) {
	dp := gtx.Dp
	ink := uint32(primary)
	border := uint32(secondary)
	enabled := v.canEdit()
	state := v.control(gtx, box, enabled, pointer.CursorPointer)
	if !enabled {
		ink, border = 0x757b85, 0x535965
	} else if state.hovered {
		border = accent
	}
	if state.clicked {
		v.toggleMute()
	}
	x, y := box.Min.X, box.Min.Y+(box.Dy()-dp(18))/2
	square := image.Rect(x, y, x+dp(18), y+dp(18))
	if v.mute {
		fill(gtx, square, dp(4), accent)
		var path clip.Path
		path.Begin(gtx.Ops)
		path.MoveTo(f32.Pt(float32(x+dp(4)), float32(y+dp(9))))
		path.LineTo(f32.Pt(float32(x+dp(8)), float32(y+dp(13))))
		path.LineTo(f32.Pt(float32(x+dp(14)), float32(y+dp(5))))
		paint.FillShape(gtx.Ops, rgb(background), clip.Stroke{Path: path.End(), Width: float32(dp(2))}.Op())
	} else {
		fill(gtx, square, dp(4), border)
		fill(gtx, square.Inset(dp(1)), dp(3), panel)
	}
	box.Min.X += dp(26)
	v.label(gtx, box, layout.W, "Удалить звук", 13, ink, false)
}
