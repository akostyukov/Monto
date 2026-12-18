package main

import (
	"math"
	"slices"
)

// A span refers to [from, to) in the source file, in seconds.
type span struct {
	from, to float64
}

func spanDuration(parts []span) float64 {
	var duration float64
	for _, part := range parts {
		duration += part.to - part.from
	}
	return duration
}

// Each piece keeps its original timestamps. The playhead and the two outer
// markers use the joined clock, including material outside the markers.
type timeline struct {
	original float64
	pieces   []span
	selected int // one-based, zero means no selection
	undo     []timelineEdit
}

// Store only the changed slice. A split or deletion needs one saved piece,
// irrespective of the number of cuts already made.
type timelineEdit struct {
	index, inserted    int
	previous           []span
	selected           int
	bounds             fragment
	position, duration float64
	reload             bool
}

func (v *editor) sourceDuration() float64 {
	if v.timeline.original > 0 {
		return v.timeline.original
	}
	return v.duration
}

// At a join the end of the left piece and the start of the right piece
// share a playhead position, but refer to different source times.
func (v *editor) sourceTime(at float64, which marker) float64 {
	if len(v.timeline.pieces) == 0 {
		return at
	}
	for i, part := range v.timeline.pieces {
		length := part.to - part.from
		if at < length-ptsEpsilon || which == markOut && at <= length+ptsEpsilon || i == len(v.timeline.pieces)-1 {
			return min(part.to, part.from+max(0, at))
		}
		at -= length
	}
	return 0
}

func (v *editor) sourceBoundary(which marker) float64 {
	return v.sourceTime(v.clipRange.boundary(which), which)
}

func (v *editor) joinedTime(source float64, which marker) (float64, bool) {
	if len(v.timeline.pieces) == 0 {
		return source, true
	}
	var at float64
	for _, part := range v.timeline.pieces {
		if source >= part.from-ptsEpsilon && source <= part.to+ptsEpsilon {
			t := at + max(0, min(part.to, source)-part.from)
			return t, math.Abs(v.sourceTime(t, which)-source) <= ptsEpsilon
		}
		at += part.to - part.from
	}
	return 0, false
}

// Adjacent pieces that were split but kept need no decoder or encoder join.
func (v *editor) retained(from, to float64) []span {
	if len(v.timeline.pieces) == 0 {
		return []span{{from, to}}
	}
	var kept []span
	var at float64
	for _, part := range v.timeline.pieces {
		end := at + (part.to - part.from)
		if end > from+ptsEpsilon && at < to-ptsEpsilon {
			s := part
			if from > at+ptsEpsilon {
				s.from += from - at
			}
			if to < end-ptsEpsilon {
				s.to -= end - to
			}
			if n := len(kept); n > 0 && kept[n-1].to == s.from {
				kept[n-1].to = s.to
			} else {
				kept = append(kept, s)
			}
		}
		at = end
	}
	return kept
}

func (v *editor) snapshot() timelineEdit {
	return timelineEdit{
		bounds:   fragment{from: v.clipRange.from, to: v.clipRange.to},
		position: v.shownTime(), duration: v.duration, selected: v.timeline.selected,
	}
}

func (v *editor) rememberBounds(before timelineEdit) {
	if before.bounds.from != v.clipRange.from || before.bounds.to != v.clipRange.to {
		v.timeline.undo = append(v.timeline.undo, before)
		v.timeline.selected = 0
	}
}

func (v *editor) splice(i, count int, reload bool, parts ...span) {
	t := &v.timeline
	edit := v.snapshot()
	edit.index, edit.inserted, edit.reload = i, len(parts), reload
	edit.previous = slices.Clone(t.pieces[i : i+count])
	t.undo = append(t.undo, edit)
	t.pieces = slices.Replace(t.pieces, i, i+count, parts...)
	t.selected = 0
}

func (v *editor) canCut() bool {
	return v.canEdit() && v.duration > 0 && v.edit == nil && !v.dragging()
}

// Return the piece containing the playhead, plus the offset within it.
func (v *editor) splitPoint() (int, float64) {
	pos := v.shownTime()
	if !v.canCut() || v.emptyRange || pos <= v.clipRange.from+ptsEpsilon || pos >= v.rangeEnd()-ptsEpsilon ||
		!v.seek.active() && (v.atOut || v.ended) {
		return -1, 0
	}
	if len(v.timeline.pieces) == 0 {
		return 0, pos
	}
	for i, s := range v.timeline.pieces {
		length := s.to - s.from
		if pos < length-ptsEpsilon {
			if pos <= ptsEpsilon {
				break
			}
			return i, pos
		}
		pos -= length
	}
	return -1, 0
}

func (v *editor) split() {
	i, offset := v.splitPoint()
	if i < 0 {
		return
	}
	t := &v.timeline
	if len(t.pieces) == 0 {
		t.original = v.duration
		t.pieces = []span{{0, v.duration}}
	}
	part := t.pieces[i]
	cut := part.from + offset
	v.splice(i, 1, false, span{part.from, cut}, span{cut, part.to})
	t.selected = i + 1
	if !v.paused {
		v.seekTo(v.shownTime(), false)
	}
	v.seek.resume = false
}

func (v *editor) pickPiece(at float64) {
	t := &v.timeline
	t.selected = 0
	if len(t.pieces) < 2 || at < v.clipRange.from || at > v.rangeEnd() {
		return
	}
	var end float64
	for i, part := range t.pieces {
		end += part.to - part.from
		if at < end-ptsEpsilon || at >= v.rangeEnd()-ptsEpsilon && end >= v.rangeEnd()-ptsEpsilon {
			t.selected = i + 1
			return
		}
	}
}

func (v *editor) selection() (span, bool) {
	i := v.timeline.selected - 1
	if i < 0 || i >= len(v.timeline.pieces) {
		return span{}, false
	}
	start := spanDuration(v.timeline.pieces[:i])
	part := v.timeline.pieces[i]
	r := span{max(start, v.clipRange.from), min(start+(part.to-part.from), v.rangeEnd())}
	return r, r.to-r.from > ptsEpsilon && (r.from > v.clipRange.from+ptsEpsilon || r.to < v.rangeEnd()-ptsEpsilon)
}

func (v *editor) deletePiece() {
	drop, ok := v.selection()
	if !ok || !v.canCut() {
		return
	}
	i := v.timeline.selected - 1
	s := v.timeline.pieces[i]
	// A marker may cut through the selected piece. Preserve the material
	// outside the markers so either handle can still be extended later.
	var rest []span
	if left := v.sourceTime(drop.from, markIn); left > s.from+ptsEpsilon {
		rest = append(rest, span{s.from, left})
	}
	if right := v.sourceTime(drop.to, markOut); right < s.to-ptsEpsilon {
		rest = append(rest, span{right, s.to})
	}
	atEnd := drop.to >= v.rangeEnd()-ptsEpsilon
	v.splice(i, 1, true, rest...)
	v.duration = spanDuration(v.timeline.pieces)
	v.clipRange.to = min(v.duration, v.clipRange.to-(drop.to-drop.from))
	if atEnd {
		drop.from = v.clipRange.to
	}
	v.reloadPreview(drop.from)
}

func (v *editor) undoEdit() {
	t := &v.timeline
	if !v.canCut() || len(t.undo) == 0 {
		return
	}
	last := len(t.undo) - 1
	edit := t.undo[last]
	t.undo[last] = timelineEdit{}
	t.undo = t.undo[:last]
	t.pieces = slices.Replace(t.pieces, edit.index, edit.index+edit.inserted, edit.previous...)
	t.selected = edit.selected
	v.clipRange = edit.bounds
	if edit.reload {
		v.duration = edit.duration
		v.reloadPreview(edit.position)
	} else {
		v.seekTo(edit.position, false)
	}
}

func (v *editor) resetTimeline() {
	if len(v.timeline.pieces) == 0 || len(v.timeline.pieces) == 1 && v.timeline.pieces[0] == (span{0, v.sourceDuration()}) {
		before := v.snapshot()
		v.wholeVideo()
		v.rememberBounds(before)
		return
	}
	pos := v.sourceTime(v.shownTime(), markIn)
	v.splice(0, len(v.timeline.pieces), true, span{0, v.sourceDuration()})
	v.duration = v.sourceDuration()
	v.clipRange = fragment{to: v.duration}
	v.reloadPreview(pos)
}
