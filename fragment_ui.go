package main

import (
	"fmt"
	"image"

	"gioui.org/f32"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
)

func (v *editor) drawHeader(gtx layout.Context, width, height int) {
	dp := gtx.Dp
	if job := v.job; job != nil {
		percent := int(job.percent.Load())
		msg := fmt.Sprintf("Экспорт   %d %%", percent)
		if job.stopping {
			msg = "Отмена…"
		}
		v.label(gtx, image.Rect(dp(50), 0, dp(185), height), layout.W, msg, 14, primary, true)
		bar := image.Rect(dp(190), height/2-dp(3), width-dp(156), height/2+dp(3))
		fill(gtx, bar, dp(3), line)
		bar.Max.X = bar.Min.X + bar.Dx()*percent/100
		fill(gtx, bar, dp(3), accent)
		if v.button(gtx, image.Rect(width-dp(130), dp(10), width-dp(16), height-dp(10)), "Отменить", !job.stopping, false) {
			job.stopping = true
			job.cancel()
		}
		return
	}
	name := v.name
	if name == "" {
		name = appName
	}
	meta := ""
	if !v.video.Empty() {
		meta = fmt.Sprintf("%d × %d", v.source.X, v.source.Y)
		if v.fps > 0 {
			meta += "   ·   " + fpsText(v.fps)
		}
	}
	export := image.Rect(width-dp(126), dp(10), width-dp(16), height-dp(10))
	info := image.Rect(dp(50), 0, export.Min.X-dp(16), height)
	switch {
	case v.issue != "":
		v.label(gtx, info, layout.W, v.issue, 13, 0xffb49a, false)
	case v.notice != "" && gtx.Now.Before(v.noticeUntil):
		v.label(gtx, info, layout.W, v.notice, 14, accent, false)
	default:
		if meta != "" {
			metaWidth := v.label(gtx, info, layout.E, meta, 13, secondary, false)
			info.Max.X -= metaWidth + dp(16)
		}
		v.label(gtx, info, layout.W, name, 14, primary, false)
	}
	if v.button(gtx, export, "Экспорт", v.canEdit() && v.duration > 0 && !v.emptyRange, true) {
		v.askOutput()
	}
}

func (v *editor) rangePanel(gtx layout.Context, x, y, end int) int {
	dp := gtx.Dp
	on := v.canEdit() && v.duration > 0
	f := &v.clipRange
	fill(gtx, image.Rect(x, y, end, y+1), 0, line)
	v.label(gtx, image.Rect(x, y+dp(8), end-dp(74), y+dp(38)), layout.W, "Фрагмент", 15, primary, true)
	if v.button(gtx, image.Rect(end-dp(64), y+dp(8), end, y+dp(38)), "Сброс", on, false) {
		v.resetTimeline()
	}
	for i, title := range []string{"Начало", "Конец"} {
		top := y + dp(46) + i*dp(36)
		m := []marker{markIn, markOut}[i]
		if v.button(gtx, image.Rect(x, top, x+dp(80), top+dp(30)), title, on, false) {
			v.markCurrent(m)
		}
		v.timeField(gtx, m, image.Rect(x+dp(88), top, end, top+dp(30)), on)
	}
	row := image.Rect(x, y+dp(115), end, y+dp(141))
	problem := ""
	if d := v.edit; d != nil && d.problem != "" {
		problem = d.problem
	} else if v.emptyRange {
		problem = "В этом интервале нет кадров"
	}
	if problem != "" {
		v.label(gtx, row, layout.W, problem, 12, 0xffb49a, false)
	} else {
		duration := "—"
		if v.ready && v.duration > 0 {
			duration = clockText(f.to - f.from)
		}
		v.label(gtx, row, layout.W, "Длина", 13, secondary, false)
		v.label(gtx, row, layout.E, duration, 13, accent, true)
	}
	return row.Max.Y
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
		box := image.Rect(left, cy+dp(6), left+w, cy+dp(30))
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
		v.mute = !v.mute
		v.previewMute(v.mute)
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
