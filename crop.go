package main

import (
	"fmt"
	"image"
	"math"
	"strconv"
	"strings"
	"time"
)

// Rectangles use half-open pixel bounds. The selection always lives in
// source pixels, including while the preview is resized or moved across DPIs.
type cropBox struct {
	size image.Point
	rect image.Rectangle
}

// Both mpv and FFmpeg apply the camera's rotation before cropping.
// The stored frame can be landscape even for a portrait recording.
func orientedSize(width, height, rotation int) image.Point {
	if rotation%180 == 90 || rotation%180 == -90 {
		return image.Pt(height, width)
	}
	return image.Pt(width, height)
}

type grip uint8

const (
	left grip = 1 << iota
	right
	top
	bottom
	move
)

func (b *cropBox) reset(size image.Point) {
	b.size = size
	b.rect = image.Rectangle{Max: size}
}

func fit(area image.Rectangle, size image.Point) image.Rectangle {
	if size.X <= 0 || size.Y <= 0 || area.Empty() {
		return image.Rectangle{}
	}
	ratio := min(float64(area.Dx())/float64(size.X), float64(area.Dy())/float64(size.Y))
	d := image.Pt(max(1, int(math.Round(float64(size.X)*ratio))),
		max(1, int(math.Round(float64(size.Y)*ratio))))
	start := area.Min.Add(area.Size().Sub(d).Div(2))
	return image.Rectangle{Min: start, Max: start.Add(d)}
}

func scalePoint(pt, from, to image.Point) image.Point {
	scale := func(n, src, dst int) int {
		return int(math.Round(float64(n) * float64(dst) / float64(max(src, 1))))
	}
	return image.Pt(scale(pt.X, from.X, to.X), scale(pt.Y, from.Y, to.Y))
}

func (b cropBox) projected(video image.Rectangle) image.Rectangle {
	return image.Rectangle{
		Min: video.Min.Add(scalePoint(b.rect.Min, b.size, video.Size())),
		Max: video.Min.Add(scalePoint(b.rect.Max, b.size, video.Size())),
	}
}

func (b cropBox) hit(pt image.Point, video image.Rectangle, margin int) grip {
	if video.Empty() || !pt.In(video.Inset(-margin)) {
		return 0
	}
	r := b.projected(video)
	if !pt.In(r.Inset(-margin)) {
		return 0
	}
	// Each white corner extends farther into the picture than the edge's
	// grab margin. Its entire visible L, including the tips, must resize
	// both axes. Preserve the normal edge zone between corners.
	dx := min(pt.X-r.Min.X, r.Max.X-pt.X)
	dy := min(pt.Y-r.Min.Y, r.Max.Y-pt.Y)
	if (dx <= margin || dy <= margin) && max(dx, dy) <= min(2*margin, r.Dx()/3, r.Dy()/3) {
		margin *= 2
	}
	var g grip
	if pt.X <= r.Min.X+margin && pt.X <= (r.Min.X+r.Max.X)/2 {
		g |= left
	} else if pt.X >= r.Max.X-margin {
		g |= right
	}
	if pt.Y <= r.Min.Y+margin && pt.Y <= (r.Min.Y+r.Max.Y)/2 {
		g |= top
	} else if pt.Y >= r.Max.Y-margin {
		g |= bottom
	}
	if g == 0 && pt.In(r) {
		return move
	}
	return g
}

func (b *cropBox) adjust(g grip, start image.Rectangle, delta image.Point) {
	clamp := func(v, lo, hi int) int { return min(hi, max(lo, v)) }
	r := start
	if g == move {
		x := clamp(delta.X, -r.Min.X, b.size.X-r.Max.X)
		y := clamp(delta.Y, -r.Min.Y, b.size.Y-r.Max.Y)
		b.rect = r.Add(image.Pt(x, y))
		return
	}
	if g&left != 0 {
		r.Min.X = clamp(r.Min.X+delta.X, 0, r.Max.X-1)
	}
	if g&right != 0 {
		r.Max.X = clamp(r.Max.X+delta.X, r.Min.X+1, b.size.X)
	}
	if g&top != 0 {
		r.Min.Y = clamp(r.Min.Y+delta.Y, 0, r.Max.Y-1)
	}
	if g&bottom != 0 {
		r.Max.Y = clamp(r.Max.Y+delta.Y, r.Min.Y+1, b.size.Y)
	}
	b.rect = r
}

type overlay struct {
	size   image.Point
	rect   image.Rectangle
	stroke int
}

// A queued command has not yet changed the visible frame. Retry the
// current rectangle after a failed reply, never an old drag position.
type overlayState struct {
	applied, requested overlay
	busy               bool
	failures           int
	retryAt            time.Time
}

const overlayAttempts = 3

func (o *overlayState) due(next overlay, now time.Time) bool {
	if o.busy {
		return false
	}
	if o.requested != next {
		o.failures, o.retryAt = 0, time.Time{}
	}
	return next != o.applied && o.failures < overlayAttempts && !now.Before(o.retryAt)
}

func (p *player) overlayResult(err error) {
	o := &p.osd
	o.busy = false
	if o.requested == (overlay{}) {
		return // the source changed before the reply
	}
	if err == nil {
		*o = overlayState{applied: o.requested}
		return
	}
	o.failures++
	if o.failures < overlayAttempts {
		o.retryAt = time.Now().Add(time.Duration(o.failures) * 100 * time.Millisecond)
	} else {
		o.retryAt = time.Time{}
		p.reportIssue("Рамка: " + err.Error())
	}
}

// mpv composites ASS vector shapes in its own output. No filter is applied
// to the recording. Only geometry changes produce a new overlay command.
func (o overlay) apply(p *player) {
	var data strings.Builder
	box := func(x, y, w, h int, ink string) {
		if w <= 0 || h <= 0 {
			return
		}
		if data.Len() > 0 {
			data.WriteByte('\n')
		}
		fmt.Fprintf(&data, "{\\an7\\pos(%d,%d)\\bord0\\shad0\\1c&H%s&\\1a&H%s&\\p1}m 0 0 l %d 0 %d %d 0 %d 0 0",
			x, y, ink[:6], ink[6:], w, w, h, h)
	}
	const (
		dim   = "140B0680" // BGR and ASS transparency
		mint  = "C2E06800"
		white = "FFFFFF00"
	)
	x, y := o.rect.Min.X, o.rect.Min.Y
	x2, y2 := o.rect.Max.X, o.rect.Max.Y
	w, h, s := o.rect.Dx(), o.rect.Dy(), o.stroke
	box(0, 0, o.size.X, y, dim)
	box(0, y2, o.size.X, o.size.Y-y2, dim)
	box(0, y, x, h, dim)
	box(x2, y, o.size.X-x2, h, dim)
	for _, px := range []int{x, x2 - s} {
		box(px, y, s, h, mint)
	}
	for _, py := range []int{y, y2 - s} {
		box(x, py, w, s, mint)
	}
	arm, thick := min(7*s, w/2, h/2), 2*s
	for _, px := range []int{x, x2 - thick} {
		box(px, y, thick, arm, white)
		box(px, y2-arm, thick, arm, white)
		box(px, (y+y2)/2-arm/2, thick, arm, white)
	}
	for _, py := range []int{y, y2 - thick} {
		box(x, py, arm, thick, white)
		box(x2-arm, py, arm, thick, white)
		box((x+x2)/2-arm/2, py, arm, thick, white)
	}
	args := []string{"osd-overlay", "1", "ass-events", data.String(),
		strconv.Itoa(o.size.X), strconv.Itoa(o.size.Y)}
	p.osd.requested, p.osd.busy, p.osd.retryAt = o, true, time.Time{}
	if err := p.client.CommandAsync(overlayReply, args); err != nil {
		p.overlayResult(err)
	}
}
