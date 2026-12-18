package main

import (
	"os"
	"time"

	"gioui.org/app"
	"gioui.org/io/system"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/widget/material"

	"monto/internal/launch"
)

func main() {
	enablePerMonitorDPI()
	go func() {
		if err := run(); err != nil {
			showError(err)
			os.Exit(1)
		}
		os.Exit(0)
	}()
	app.Main()
}

func run() error {
	session, err := launch.Attach()
	if err != nil {
		return err
	}
	defer session.Close()
	w := new(app.Window)
	w.Option(app.Title(appName), app.Size(1140, 710), app.MinSize(820, 560))
	w.Perform(system.ActionCenter)
	var ops op.Ops
	var ui *editor
	var host *videoHost
	for {
		switch e := w.Event().(type) {
		case app.DestroyEvent:
			return e.Err
		case app.Win32ViewEvent:
			if e.HWND == 0 || host != nil {
				continue
			}
			host, err = newHost(w, e.HWND)
			if err != nil {
				return err
			}
			p, err := newPlayer(host.handle)
			if err != nil {
				return err
			}
			defer p.close()
			ui = &editor{player: p, theme: material.NewTheme(), invalidate: w.Invalidate,
				pick: host.chooseFile, pickOutput: host.chooseOutput, cursor: host.cursor}
			defer ui.stopExport()
			if err := session.Ready(); err != nil {
				return err
			}
			if len(os.Args) > 1 {
				ui.open(os.Args[1])
			}
		case app.FrameEvent:
			gtx := app.NewContext(&ops, e)
			if ui != nil {
				ui.windowFrame(gtx, host)
			}
			e.Frame(gtx.Ops)
		}
	}
}

func (v *editor) windowFrame(gtx layout.Context, host *videoHost) {
	// Several drops can be coalesced into one window invalidation.
	for range len(host.files) {
		v.handleFileChoice(<-host.files)
	}
	v.poll(gtx.Now, v.drag != 0)
	v.frame(gtx)
	if v.job != nil && !v.pressed {
		v.pollExport(gtx.Now)
		if v.job == nil {
			gtx.Execute(op.InvalidateCmd{})
		}
	}
	host.place(v.video)
	v.updateOverlay(gtx)
	if v.dragging() {
		return // input already requested the next mouse position
	}
	if v.loading || v.reloading || v.ready && v.paused {
		v.waitForEvent(v.invalidate)
	}
	if next := v.nextFrame(gtx.Now); !next.IsZero() {
		gtx.Execute(op.InvalidateCmd{At: next})
	}
}

// Playback only needs a transport clock. A paused window sleeps until
// input, a player event, an export update or the earliest actual deadline.
func (v *editor) nextFrame(now time.Time) time.Time {
	var next time.Time
	schedule := func(at time.Time) {
		if !at.IsZero() && (next.IsZero() || at.Before(next)) {
			next = at
		}
	}
	if v.ready {
		if !v.paused {
			schedule(now.Add(time.Second / 30))
		}
		if !v.reloading {
			if v.seek.active() || v.seek.queuedStep != 0 && !v.seek.running {
				schedule(now.Add(5 * time.Millisecond))
			} else {
				schedule(v.nextMetadata)
			}
			schedule(v.osd.retryAt)
		}
		if v.issue != "" {
			schedule(v.issueUntil)
		}
	}
	if v.notice != "" && now.Before(v.noticeUntil) {
		schedule(v.noticeUntil)
	}
	return next
}

func (v *editor) handleFileChoice(choice fileChoice) {
	if !choice.dropped {
		v.choosing = false
	}
	switch {
	case choice.err != nil:
		v.reportIssue(choice.err.Error())
	case choice.name == "":
		return
	case choice.save:
		v.startExport(choice.name)
	default:
		v.open(choice.name)
	}
}
