package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"
)

// The worker receives a snapshot. All editor and mpv state stays on the UI goroutine.
type exportJob struct {
	cancel   context.CancelFunc
	percent  atomic.Int32
	done     chan error
	output   string
	stopping bool
}

const exportCanceled = "Отменено"

func (j *exportJob) stop() {
	if !j.stopping {
		j.stopping = true
		j.cancel()
	}
}

func (v *editor) askOutput() {
	if !v.canEdit() || v.duration <= 0 || v.emptyRange {
		return
	}
	v.issue, v.notice = "", ""
	exe, err := os.Executable()
	if err != nil {
		v.reportIssue("Не удалось определить папку " + appName)
		return
	}
	v.tools, err = findMediaTools(filepath.Dir(exe))
	if err != nil {
		v.reportIssue(err.Error())
		return
	}
	v.choosing = true
	go v.pickOutput(v.path)
}

func (v *editor) startExport(output string) {
	if !v.canEdit() || v.emptyRange {
		return
	}
	if !v.paused {
		v.setPaused(true)
	}
	v.seek.resume = false
	parts := v.retained(v.clipRange.from, v.clipRange.to)
	if len(parts) == 0 {
		v.reportIssue("В выбранном интервале нет кадров")
		return
	}
	r := exportRequest{input: v.path, original: v.original, output: output, source: v.source, crop: v.crop.rect,
		duration: v.sourceDuration(), parts: parts, mute: v.mute}
	ctx, cancel := context.WithCancel(context.Background())
	job := &exportJob{cancel: cancel, done: make(chan error, 1), output: output}
	v.job = job
	tools, invalidate := v.tools, v.invalidate
	go func() {
		job.done <- tools.runExport(ctx, r, func(n float64) {
			percent := int32(n * 100)
			if job.percent.Swap(percent) != percent && invalidate != nil {
				invalidate()
			}
		})
		if invalidate != nil {
			invalidate()
		}
	}()
}

func (v *editor) pollExport(now time.Time) {
	job := v.job
	if job == nil {
		return
	}
	select {
	case err := <-job.done:
		if !job.stopping {
			job.cancel()
		}
		v.notice = ""
		switch {
		// A successful return means publication won the race with cancel.
		case err == nil:
			v.notice = "Сохранено · " + filepath.Base(job.output)
		case job.stopping || errors.Is(err, context.Canceled):
			v.notice = exportCanceled
		default:
			v.reportIssue(err.Error())
		}
		v.noticeUntil = now.Add(2500 * time.Millisecond)
		v.job = nil
	default:
	}
}

func (v *editor) stopExport() {
	if v.job != nil {
		v.job.stop()
		<-v.job.done
	}
}
