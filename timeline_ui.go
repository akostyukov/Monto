package main

import (
	"image"

	"gioui.org/io/pointer"
	"gioui.org/layout"
)

// Keep editing commands together below the preview, separate from playback.
func (v *editor) editBar(gtx layout.Context, r image.Rectangle) {
	dp := gtx.Dp
	x := r.Min.X
	button := func(width, keyWidth int, label, key string, enabled bool) bool {
		box := image.Rect(x, r.Min.Y, x+width, r.Max.Y)
		x = box.Max.X + dp(8)
		state := v.control(gtx, box, enabled, pointer.CursorPointer)
		bg, ink, hint := uint32(surface), uint32(primary), uint32(secondary)
		if !enabled {
			bg, ink, hint = 0x202329, 0x737b88, 0x737b88
		} else if state.hovered {
			bg, hint = 0x3c434e, accent
			if state.pressed {
				bg = 0x285e57
			}
		}
		fill(gtx, box, dp(6), bg)
		tag := image.Rect(box.Max.X-keyWidth-dp(6), box.Min.Y+dp(6), box.Max.X-dp(6), box.Max.Y-dp(6))
		fill(gtx, tag, dp(4), panel)
		v.label(gtx, tag, layout.Center, key, 11, hint, false)
		v.label(gtx, image.Rect(box.Min.X, box.Min.Y, tag.Min.X, box.Max.Y), layout.Center, label, 13, ink, false)
		return state.clicked
	}
	index, _ := v.splitPoint()
	if button(dp(116), dp(20), "Разрезать", "S", index >= 0) {
		v.split()
	}
	selected, canDelete := v.selection()
	if button(dp(112), dp(30), "Удалить", "Del", v.canCut() && canDelete) {
		v.deletePiece()
		canDelete = false
	}
	if button(dp(142), dp(48), "Отменить", "Ctrl+Z", v.canCut() && len(v.timeline.undo) > 0) {
		v.undoEdit()
		selected, canDelete = v.selection()
	}
	reset := image.Rect(r.Max.X-dp(120), r.Min.Y, r.Max.X, r.Max.Y)
	mute := image.Rect(reset.Min.X-dp(144), r.Min.Y, reset.Min.X-dp(16), r.Max.Y)
	info := image.Rect(x+dp(8), r.Min.Y, mute.Min.X-dp(12), r.Max.Y)
	if canDelete && info.Dx() >= dp(106) {
		caption := clockText(selected.to - selected.from)
		if info.Dx() >= dp(210) {
			caption = "Выбрано   " + caption
		}
		v.label(gtx, info, layout.W, caption, 13, accent, true)
	}
	v.muteBox(gtx, mute)
	if v.button(gtx, reset, "Сбросить всё", v.canReset(), false) {
		v.resetEdits()
	}
}

func (v *editor) drawPieces(gtx layout.Context, cy int) {
	if len(v.timeline.pieces) < 2 {
		return
	}
	dp := gtx.Dp
	h := dp(7)
	var at float64
	for i, part := range v.timeline.pieces {
		end := at + (part.to - part.from)
		a, b := max(at, v.clipRange.from), min(end, v.clipRange.to)
		at = end
		if b <= a+ptsEpsilon {
			continue
		}
		left, right := v.timeX(a), v.timeX(b)
		box := image.Rect(left, cy-h, max(left+1, right), cy+h)
		ink := uint32(0x39796e)
		if i+1 == v.timeline.selected {
			ink = accent
		} else if v.mouse.In(box) {
			ink = 0x519f91
		}
		fill(gtx, box, dp(2), ink)
		if a > v.clipRange.from+ptsEpsilon {
			fill(gtx, image.Rect(left-dp(2), cy-h, left+dp(2), cy+h), 0, panel)
			fill(gtx, image.Rect(left, cy-h-dp(2), left+1, cy+h+dp(2)), 0, primary)
		}
	}
}
