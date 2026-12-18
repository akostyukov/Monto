package main

import (
	"context"
	"errors"
	"image"
	"testing"
	"time"

	"gioui.org/layout"
	"gioui.org/op"
)

func TestExportButton(t *testing.T) {
	v := timelineEditor()
	gtx := layout.Context{Now: time.Now(), Ops: new(op.Ops)}
	box := image.Rect(676, 502, 804, 542)
	click := func(x int) {
		gtx.Ops.Reset()
		v.mouse = image.Pt(x, 522)
		v.down, v.click = v.mouse, true
		v.exportButton(gtx, box)
	}
	stops := 0
	job := &exportJob{done: make(chan error, 1), cancel: func() { stops++ }}
	job.percent.Store(53)
	v.job = job
	click(740)
	click(740)
	if stops != 0 || job.stopping || v.choosing {
		t.Fatal("clicking progress interrupted the export")
	}
	click(620)
	click(620)
	if !job.stopping || stops != 1 {
		t.Fatal("cancel must stop exactly once")
	}
	job.done <- context.Canceled
	v.pollExport(gtx.Now)
	if v.job != nil || v.notice != exportCanceled || stops != 1 || v.issue != "" {
		t.Fatal("wrong cancellation result", v.notice, v.issue, stops)
	}

	job = &exportJob{done: make(chan error, 1), cancel: func() {}, output: "out.mp4"}
	v.job = job
	job.percent.Store(100)
	click(620)
	if job.stopping {
		t.Fatal("cancel was still active after publication")
	}
	job.done <- nil
	v.pollExport(gtx.Now)
	click(740)
	until := gtx.Now.Add(2500 * time.Millisecond)
	if v.notice == "" || v.notice == exportCanceled || v.nextFrame(gtx.Now) != until || !v.nextFrame(until).IsZero() {
		t.Fatal("completion did not schedule the return to Export")
	}

	v.job = &exportJob{done: make(chan error, 1), cancel: func() {}}
	v.job.done <- errors.New("export failed")
	v.pollExport(gtx.Now)
	if v.notice != "" || v.issue != "export failed" {
		t.Fatal("failed export reported success")
	}
}
