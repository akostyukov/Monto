package main

import (
	"image"
	"time"

	"gioui.org/io/event"
	"gioui.org/io/key"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/widget/material"
)

const appName = "Monto"

type editor struct {
	*player
	invalidate   func()
	previous     *player // playback state until the replacement proves playable
	pendingOpen  string
	theme        *material.Theme
	pick         func()
	pickOutput   func(string)
	cursor       func() (image.Point, bool)
	choosing     bool
	timeline     timeline
	markerBefore timelineEdit
	mute         bool
	tools        mediaTools
	job          *exportJob
	notice       string
	noticeUntil  time.Time

	crop  cropBox
	video image.Rectangle
	track image.Rectangle

	drag       grip
	start      image.Rectangle
	anchor     dragAnchor
	down       image.Point
	mouse      image.Point
	click      bool
	pressed    bool
	owner      pointer.ID
	sourceType pointer.Source
}

// Changing drag speed starts a new movement from the current edit. Keep
// down and start intact for click detection and a single undo per gesture.
type dragAnchor struct {
	mouse   image.Point
	crop    image.Rectangle
	seconds float64
	fine    bool
}

func (v *editor) open(path string) {
	if v.job != nil || v.choosing {
		return
	}
	if v.loading || v.reloading {
		v.pendingOpen = path
		return
	}
	before := *v.player
	v.player.open(path)
	if !v.loading {
		return
	}
	if before.ready {
		v.previous = &before
	}
	v.notice = ""
	v.drag, v.pressed = 0, false
}

func (v *editor) poll(now time.Time, resizing bool) {
	opening := v.loading
	v.player.poll(now, resizing)
	if opening && !v.loading {
		v.finishOpen()
	}
	if v.pendingOpen != "" && !v.loading && !v.reloading {
		path := v.pendingOpen
		v.pendingOpen = ""
		v.open(path)
	}
	if v.ready && v.issue != "" && !now.Before(v.issueUntil) {
		v.issue = ""
	}
}

func (v *editor) finishOpen() {
	previous := v.previous
	v.previous = nil
	if v.ready {
		v.timeline, v.markerBefore, v.crop = timeline{}, timelineEdit{}, cropBox{}
		v.setMute(false)
		return
	}
	if previous == nil {
		return
	}
	// loadfile replaced mpv's stream, but the timeline, crop, mute and
	// undo history still belong to the previous recording.
	at, message := previous.shownTime(), v.issue
	v.switchRecording(*previous)
	v.seek, v.clipRange.held = seekControl{}, noMarker
	v.setPaused(true)
	v.previewMute(v.mute)
	v.reportIssue(message)
	v.loadPreview(at, true)
}

func (v *editor) browse() {
	if !v.choosing && v.job == nil {
		v.choosing = true
		go v.pick()
	}
}

func (v *editor) canEdit() bool {
	return v.ready && !v.reloading && !v.video.Empty() && !v.choosing && v.job == nil
}

func (v *editor) setMute(mute bool) {
	if v.mute == mute {
		return
	}
	v.mute = mute
	if v.client != nil {
		v.previewMute(mute)
	}
}

func (v *editor) updateOverlay(gtx layout.Context) {
	if v.video.Empty() || v.reloading {
		v.osd = overlayState{busy: v.osd.busy}
		return
	}
	next := overlay{
		size:   v.video.Size(),
		rect:   v.crop.projected(v.video).Sub(v.video.Min),
		stroke: max(1, gtx.Dp(2)),
	}
	if v.osd.due(next, gtx.Now) {
		next.apply(v.player)
		if !v.osd.busy {
			gtx.Execute(op.InvalidateCmd{})
		}
	}
}

func (v *editor) frame(gtx layout.Context) {
	dp := gtx.Dp
	size := gtx.Constraints.Max
	pad, header, footer := dp(16), dp(56), size.Y-dp(118)
	area := image.Rect(pad, header+pad, size.X-pad, footer-pad)
	// The brackets extend 12 dp beyond the ends of the track.
	inset := pad + dp(12)
	v.track = image.Rect(inset, footer+dp(6), size.X-inset, footer+dp(32))
	v.video = image.Rectangle{}
	if v.ready && v.source.X > 0 {
		area.Max.Y -= dp(44)
		if v.clipRange.to <= 0 || v.clipRange.to > v.duration+ptsEpsilon {
			v.wholeVideo()
		}
		if v.crop.size != v.source {
			v.crop.reset(v.source)
		}
		v.video = fit(area, v.display)
	}

	v.input(gtx)
	v.processSeek(gtx.Now)
	full := clip.Rect(image.Rectangle{Max: size}).Push(gtx.Ops)
	event.Op(gtx.Ops, v)
	v.draw(gtx, area, header, footer)
	full.Pop()
	if v.click {
		gtx.Execute(op.InvalidateCmd{})
	}
}

func (v *editor) hit(gtx layout.Context) grip {
	if !v.canEdit() {
		return 0
	}
	return v.crop.hit(v.mouse, v.video, gtx.Dp(10))
}

func (v *editor) dragging() bool {
	return v.drag != 0 || v.seek.dragging
}

func (v *editor) input(gtx layout.Context) {
	v.click = false
	filters := v.inputFilters()
	for {
		e, ok := gtx.Event(filters...)
		if !ok {
			break
		}
		switch e := e.(type) {
		case key.Event:
			v.handleKey(e)
		case pointer.Event:
			v.handlePointer(gtx, e)
		}
	}
	// Use just the newest position for this frame. While the mouse is held,
	// queued move events can trail the cursor or be absent altogether.
	if v.dragging() {
		if v.sourceType == pointer.Mouse && v.cursor != nil {
			if pt, ok := v.cursor(); ok {
				v.mouse = pt
			}
		}
		v.dragTo()
		gtx.Execute(op.InvalidateCmd{})
	}
	v.updateCursor(gtx)
}

func (v *editor) inputFilters() []event.Filter {
	return []event.Filter{
		pointer.Filter{Target: v, Kinds: pointer.Press | pointer.Drag | pointer.Release |
			pointer.Move | pointer.Cancel | pointer.Leave},
		key.Filter{Name: key.NameSpace},
		key.Filter{Name: key.NameLeftArrow},
		key.Filter{Name: key.NameRightArrow},
		key.Filter{Name: key.NameShift, Optional: key.ModShift},
		key.Filter{Name: "S"},
		key.Filter{Name: key.NameDeleteForward},
		key.Filter{Name: "Z", Required: key.ModCtrl},
		key.Filter{Name: key.NameEscape},
		key.Filter{Name: "O", Required: key.ModCtrl},
	}
}

func (v *editor) handleKey(e key.Event) {
	if e.Name == key.NameShift {
		v.setPrecision(e.State == key.Press)
		return
	}
	if e.State != key.Press || v.choosing {
		return
	}
	switch e.Name {
	case key.NameEscape:
		v.timeline.selected = 0
	case key.NameSpace:
		v.toggle()
	case key.NameLeftArrow:
		v.step(false)
	case key.NameRightArrow:
		v.step(true)
	case "S":
		v.split()
	case key.NameDeleteForward:
		v.deletePiece()
	case "Z":
		v.undoEdit()
	case "O":
		v.browse()
	}
}

func (v *editor) handlePointer(gtx layout.Context, e pointer.Event) {
	if v.pressed && e.PointerID != v.owner && e.Kind != pointer.Cancel {
		return
	}
	switch e.Kind {
	case pointer.Press:
		v.pointerPress(gtx, e)
	case pointer.Drag, pointer.Move:
		v.setPrecision(e.Modifiers.Contain(key.ModShift))
		v.mouse = e.Position.Round()
	case pointer.Release:
		if !v.pressed {
			return
		}
		v.mouse = e.Position.Round()
		v.dragTo()
		v.click = !v.dragging()
		fallthrough
	case pointer.Cancel:
		if v.seek.dragging {
			v.finishTimelineDrag(gtx, e.Kind == pointer.Release)
		} else if v.drag != 0 {
			v.rememberCrop(v.start)
		}
		v.drag, v.pressed, v.clipRange.held = 0, false, noMarker
	case pointer.Leave:
		if !v.pressed {
			v.mouse = image.Pt(-1, -1)
		}
	}
}

func (v *editor) pointerPress(gtx layout.Context, e pointer.Event) {
	if v.pressed || v.choosing || e.Buttons&pointer.ButtonPrimary == 0 {
		return
	}
	v.mouse, v.owner, v.sourceType = e.Position.Round(), e.PointerID, e.Source
	v.pressed, v.down = true, v.mouse
	v.anchor = dragAnchor{mouse: v.down, crop: v.crop.rect}
	if which := v.markerAt(gtx); which != noMarker {
		v.markerBefore = v.snapshot()
		f := &v.clipRange
		f.held, v.anchor.seconds = which, f.from
		if which == markOut {
			v.anchor.seconds = f.to
		}
		v.previewBoundary()
	} else if v.ready && !v.reloading && v.duration > 0 && v.overTrack(gtx) {
		v.seek.begin(v.shownTime(), v.duration, v.track, v.mouse.X, gtx.Dp(8), !v.paused && !v.ended)
		if !v.paused {
			v.setPaused(true)
		}
	}
	v.drag, v.start = v.hit(gtx), v.crop.rect
	gtx.Execute(pointer.GrabCmd{Tag: v, ID: e.PointerID})
	v.dragTo()
	v.setPrecision(e.Modifiers.Contain(key.ModShift))
}

func (v *editor) finishTimelineDrag(gtx layout.Context, released bool) {
	if v.clipRange.held != noMarker {
		v.rememberBounds(v.markerBefore)
	} else if released && v.canEdit() {
		// A single fine step is already a drag, even within click tolerance.
		dx := v.mouse.X - v.down.X
		if !v.anchor.fine && v.anchor.mouse == v.down && dx <= gtx.Dp(4) && dx >= -gtx.Dp(4) {
			// A click selects the piece under the pointer even if
			// it is within the grab radius of the playhead.
			at := float64(v.mouse.X-v.track.Min.X) * v.duration / float64(max(1, v.track.Dx()))
			v.pickPiece(max(0, min(at, v.duration)))
			if v.timeline.selected != 0 {
				v.seek.resume = false
			}
		} else {
			v.timeline.selected = 0
		}
	}
	v.seek.release(gtx.Now)
}

func (v *editor) updateCursor(gtx layout.Context) {
	g := v.drag
	if g == 0 {
		g = v.hit(gtx)
	}
	switch g {
	case left, right:
		pointer.CursorEastWestResize.Add(gtx.Ops)
	case top, bottom:
		pointer.CursorNorthSouthResize.Add(gtx.Ops)
	case left | top, right | bottom:
		pointer.CursorNorthWestSouthEastResize.Add(gtx.Ops)
	case right | top, left | bottom:
		pointer.CursorNorthEastSouthWestResize.Add(gtx.Ops)
	case move:
		pointer.CursorAllScroll.Add(gtx.Ops)
	default:
		if v.clipRange.held != noMarker || v.markerAt(gtx) != noMarker {
			pointer.CursorEastWestResize.Add(gtx.Ops)
		} else if v.ready && v.overTrack(gtx) {
			pointer.CursorPointer.Add(gtx.Ops)
		}
	}
}

func (v *editor) setPrecision(fine bool) {
	if !v.dragging() || v.anchor.fine == fine {
		return
	}
	v.anchor = dragAnchor{mouse: v.mouse, crop: v.crop.rect, seconds: v.seek.target, fine: fine}
	if !fine && v.seek.dragging && v.clipRange.held == noMarker {
		// Resume normal scrubbing from the adjusted time, even if the pointer
		// is now some distance from the playhead.
		v.seek.offset = float64(v.mouse.X-v.track.Min.X) - float64(v.track.Dx())*v.seek.target/v.duration
	}
}

func (v *editor) dragTo() {
	delta := v.mouse.Sub(v.anchor.mouse)
	if v.clipRange.held != noMarker || v.seek.dragging {
		if !v.anchor.fine && v.clipRange.held == noMarker {
			v.movePlayhead(v.mouse.X, v.track)
			return
		}
		t := v.anchor.seconds + v.dragSeconds(delta.X)
		if v.clipRange.held != noMarker {
			t = v.setBoundary(v.clipRange.held, t)
		}
		v.seek.aim(v.clampTime(t))
	} else if v.drag != 0 && !v.video.Empty() {
		var offset image.Point
		if v.anchor.fine {
			offset.X = delta.X / fineStep(v.video.Dx(), float64(v.crop.size.X))
			offset.Y = delta.Y / fineStep(v.video.Dy(), float64(v.crop.size.Y))
		} else {
			offset = scalePoint(delta, v.video.Size(), v.crop.size)
		}
		v.crop.adjust(v.drag, v.anchor.crop, offset)
	}
}
