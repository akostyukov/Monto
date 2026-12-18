package main

import (
	"fmt"
	"time"

	mpv "github.com/gen2brain/go-mpv"
)

// While the UI is idle a single waiter can wake it for a frame step,
// an asynchronous reply or a file load. Only one WaitEvent may run at a
// time. Its data belongs to mpv until the next call, made by the UI.
func (p *player) waitForEvent(invalidate func()) {
	if p.waiting != nil || invalidate == nil {
		return
	}
	client, result := p.client, make(chan *mpv.Event, 1)
	p.waiting = result
	go func() {
		result <- client.WaitEvent(-1)
		invalidate()
	}()
}

func (p *player) nextEvent() *mpv.Event {
	if p.waiting == nil {
		return p.client.WaitEvent(0)
	}
	select {
	case event := <-p.waiting:
		p.waiting = nil
		return event
	default:
		return nil
	}
}

func (p *player) close() {
	if p.waiting != nil {
		p.client.Wakeup()
		<-p.waiting
	}
	p.client.TerminateDestroy()
}

func (p *player) loadFailed(message string) {
	p.command("stop")
	p.ready, p.loading, p.reloading, p.awaitingFrame = false, false, false, false
	p.paused = true
	p.reportIssue(message)
}

func (p *player) fileLoaded(now time.Time) {
	if p.client.GetPropertyString("vid") == "no" || p.client.GetPropertyString("current-tracks/video/albumart") == "yes" {
		p.loadFailed("В файле нет видеодорожки")
		return
	}
	// FILE_LOADED can precede a decode failure. Only commit the new
	// recording once mpv has actually presented the first video frame.
	if p.loading {
		p.awaitingFrame = true
		return
	}
	if p.reloading {
		p.reloading = false
		// A seek across a source gap can take a decoder several
		// frames. Keep the first frames after the join visible.
		if p.joined {
			if err := p.client.SetPropertyString("file-local-options/framedrop", "no"); err != nil {
				p.reportIssue("Воспроизведение стыков: " + err.Error())
			}
		}
		p.seek.release(now)
	}
	p.ready = true
	p.nextMetadata, p.metadataRetries = now, 0
}

func (p *player) playbackRestarted(now time.Time) {
	p.seek.running = false
	if !p.awaitingFrame {
		return
	}
	// The output can still contain the last frame of the previous
	// recording. Check the decoder for this file, not the output.
	if w, ok := p.number("video-dec-params/w"); !ok || w < 1 {
		p.loadFailed("Не удалось прочитать первый кадр")
		return
	}
	p.awaitingFrame, p.loading, p.ready = false, false, true
	p.nextMetadata, p.metadataRetries = now, 0
}

func (p *player) commandReply(ev *mpv.Event) {
	switch ev.ReplyUserdata {
	case overlayReply:
		p.overlayResult(ev.Error)
	case seekReply:
		p.seek.inFlight = false
		if ev.Error != nil {
			p.seek.running, p.seek.resume = false, false
			p.reportIssue("Перемотка: " + ev.Error.Error())
		}
	}
}

func (p *player) propertyChanged(prop mpv.EventProperty) {
	switch prop.Name {
	case "time-pos":
		// Don't replace the last displayed position with mpv's
		// provisional seek target while waiting for a decoded frame.
		if p.seek.settling && p.seek.running {
			return
		}
		p.updatePosition(prop.Data)
	case "duration":
		if duration, ok := prop.Data.(float64); ok && duration > 0 && p.ready && !p.joined && !p.reloading {
			p.duration = duration
		}
	case "pause":
		p.paused = prop.Data == 1
	case "eof-reached":
		p.ended = prop.Data == 1
	}
}

// Refresh metadata outside mouse drags. Duration and geometry may become
// available after FILE_LOADED.
func (p *player) poll(now time.Time, resizing bool) {
	for range 64 {
		ev := p.nextEvent()
		if ev == nil || ev.EventID == mpv.EventNone {
			break
		}
		switch ev.EventID {
		case mpv.EventFileLoaded:
			p.fileLoaded(now)
		case mpv.EventVideoReconfig:
			p.nextMetadata, p.metadataRetries = now, 0
		case mpv.EventSeek:
			p.seek.running = true
		case mpv.EventPlaybackRestart:
			p.playbackRestarted(now)
		case mpv.EventCommandReply:
			p.commandReply(ev)
		case mpv.EventPropertyChange:
			p.propertyChanged(ev.Property())
		case mpv.EventEnd:
			end := ev.EndFile()
			if end.Reason == mpv.EndFileError {
				p.loadFailed(fmt.Sprintf("Не удалось открыть видео: %v", end.Error))
			} else if end.Reason == mpv.EndFileEOF && p.awaitingFrame {
				p.loadFailed("Не удалось прочитать первый кадр")
			}
		case mpv.EventShutdown:
			p.ready, p.loading = false, false
			p.reportIssue("Видеоплеер завершил работу")
		}
	}
	if !p.ready || p.reloading || resizing || p.seek.active() || p.nextMetadata.IsZero() || now.Before(p.nextMetadata) {
		return
	}
	p.nextMetadata = time.Time{}
	if !p.joined {
		if duration, ok := p.number("duration"); ok && duration > 0 {
			p.duration = duration
		}
	}
	p.geometry()
	if (p.duration <= 0 || p.source.X <= 0 || p.fps <= 0) && p.metadataRetries < 3 {
		p.metadataRetries++
		p.nextMetadata = now.Add(500 * time.Millisecond)
	}
}
