package main

import (
	"fmt"
	"image"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	mpv "github.com/gen2brain/go-mpv"
)

// Only the UI goroutine changes player state. mpv owns decoding and
// presentation. The refresh rate of the UI never dictates the video rate.
type player struct {
	client     *mpv.Mpv
	waiting    chan *mpv.Event
	name       string
	path       string
	original   os.FileInfo
	issue      string
	issueUntil time.Time

	loading, ready, paused, ended bool
	awaitingFrame                 bool
	source, display               image.Point
	position, duration, fps       float64
	nextMetadata                  time.Time
	metadataRetries               int
	osd                           overlayState
	seek                          seekControl
	clipRange                     fragment
	appliedEnd                    float64
	atOut                         bool
	emptyRange                    bool
	reloading, joined             bool
}

const (
	overlayReply uint64 = iota + 1
	seekReply
)

func newPlayer(hostID uintptr) (*player, error) {
	// The Win32 port gives mpv a dedicated child area. The GPU is free to
	// present directly into it, without round-tripping full frames via Go.
	options := [][2]string{
		{"config", "no"}, {"load-scripts", "no"}, {"terminal", "no"},
		{"input-default-bindings", "no"}, {"input-vo-keyboard", "no"},
		{"input-cursor", "no"}, {"drag-and-drop", "no"},
		{"wid", strconv.FormatUint(uint64(uint32(hostID)), 10)},
		{"vo", "gpu-next,gpu"}, {"gpu-api", "d3d11"}, {"hwdec", "auto-safe"},
		{"osd-bitmap-max-size", "2"},
		{"keep-open", "yes"}, {"idle", "yes"}, {"framedrop", "vo"},
	}
	return initPlayer(options)
}

func initPlayer(options [][2]string) (*player, error) {
	m := mpv.New()
	if m == nil {
		return nil, fmt.Errorf("Не удалось создать плеер libmpv")
	}
	// When the first excluded frame is a keyframe, decode from just
	// before it so mpv can still display the final included frame.
	options = append(options, [2]string{"hr-seek", "yes"}, [2]string{"hr-seek-demuxer-offset", "0.05"})
	for _, opt := range options {
		if err := m.SetOptionString(opt[0], opt[1]); err != nil {
			m.Destroy()
			return nil, fmt.Errorf("Параметр mpv %s: %w", opt[0], err)
		}
	}
	if err := m.Initialize(); err != nil {
		m.Destroy()
		return nil, fmt.Errorf("Запуск libmpv: %w", err)
	}
	// Read playback state from the event queue. Never wait for the decoder
	// to answer synchronous property queries on every mouse move.
	for i, name := range []string{"time-pos", "pause", "eof-reached", "duration"} {
		format := mpv.FormatFlag
		if name == "time-pos" || name == "duration" {
			format = mpv.FormatDouble
		}
		if err := m.ObserveProperty(uint64(i+1), name, format); err != nil {
			m.TerminateDestroy()
			return nil, fmt.Errorf("Свойство плеера %s: %w", name, err)
		}
	}
	return &player{client: m, paused: true}, nil
}

func (p *player) reportIssue(message string) {
	p.issue = message
	p.issueUntil = time.Now().Add(6 * time.Second)
}

func (p *player) command(args ...string) bool {
	if err := p.client.Command(args); err != nil {
		p.reportIssue(fmt.Sprintf("Команда %s: %v", args[0], err))
		return false
	}
	return true
}

// The client and any outstanding WaitEvent or overlay reply belong
// to the window and survive both a new load and a rollback.
func (p *player) switchRecording(next player) {
	next.client, next.waiting = p.client, p.waiting
	next.osd = overlayState{busy: p.osd.busy}
	*p = next
}

func (p *player) open(path string) {
	if !supportedContainer(filepath.Ext(path)) {
		p.reportIssue("Выбери запись " + inputFormatLabel)
		return
	}
	path, err := filepath.Abs(path)
	if err != nil {
		p.reportIssue(err.Error())
		return
	}
	info, err := recordingInfo(path)
	if err != nil {
		p.reportIssue(err.Error())
		return
	}
	if !p.command("loadfile", path, "replace") {
		return
	}
	p.switchRecording(player{name: filepath.Base(path), path: path, original: info, loading: true})
	p.setPaused(false)
}

// mpv's edit decision list presents the kept spans as one seekable media
// stream. Byte-counted file names also support commas, semicolons and UTF-8.
func previewSource(path string, duration float64, parts []span) string {
	if len(parts) == 1 && parts[0] == (span{0, duration}) {
		return path
	}
	var edl strings.Builder
	edl.WriteString("edl://")
	for i, part := range parts {
		if i != 0 {
			edl.WriteByte(';')
		}
		fmt.Fprintf(&edl, "%%%d%%%s,%.9f,%.9f", len(path), path, part.from, part.to-part.from)
	}
	return edl.String()
}

func (v *editor) reloadPreview(at float64) {
	v.loadPreview(at, false)
}

func (v *editor) loadPreview(at float64, force bool) {
	p := v.player
	p.emptyRange, p.atOut, p.ended = false, false, false
	// Any command already sent still has a reply in this client's queue.
	p.seek.running = false
	p.seekTo(at, false)
	if p.client == nil {
		return
	}
	src := previewSource(p.path, v.sourceDuration(), v.retained(0, p.duration))
	if !force && !p.joined && src == p.path {
		return
	}
	if !p.command("loadfile", src, "replace") {
		p.ready = false
		return
	}
	p.joined = src != p.path
	p.appliedEnd = 0
	p.reloading = true
	p.osd = overlayState{busy: p.osd.busy}
}

func (p *player) setFlag(name string, enabled bool) error {
	value := "no"
	if enabled {
		value = "yes"
	}
	return p.client.SetPropertyString(name, value)
}

func (p *player) previewMute(muted bool) {
	if err := p.setFlag("mute", muted); err != nil {
		p.reportIssue("Звук предпросмотра: " + err.Error())
	}
}

func (p *player) setPaused(paused bool) {
	if err := p.setFlag("pause", paused); err != nil {
		p.reportIssue("Пауза: " + err.Error())
		return
	}
	p.paused = paused
}

func (p *player) toggle() {
	if !p.ready || p.seek.dragging || p.emptyRange {
		return
	}
	p.seek.queuedStep = 0
	if p.seek.settling {
		if p.seek.target >= p.rangeEnd() {
			p.seekTo(p.clipRange.from, true)
		} else {
			p.seek.resume = !p.seek.resume
		}
		return
	}
	if p.ended || p.atOut || p.position >= p.rangeEnd() || p.position < p.clipRange.from-ptsEpsilon {
		p.seekTo(p.clipRange.from, true)
		return
	}
	p.setPaused(!p.paused)
}

func (p *player) step(forward bool) {
	if !p.ready || p.seek.dragging || p.emptyRange {
		return
	}
	p.seek.resume = false
	if !p.paused {
		p.setPaused(true)
	}
	if p.seek.active() || p.seek.running || p.reloading || !p.decodedPosition() {
		p.seek.queuedStep = -1
		if forward {
			p.seek.queuedStep = 1
		}
		return
	}
	p.seek.queuedStep = 0
	if forward {
		if p.ended || p.atOut || p.position >= p.rangeEnd() {
			return
		}
		p.command("frame-step")
	} else {
		// Near the in point a native back-step could decode an excluded
		// frame. Seek to the first included one, allowing for MKV rounding.
		if start := p.clipRange.from; start > 0 && p.position-start <= p.frameTolerance() {
			p.seekTo(start, false)
			return
		}
		p.atOut = false
		p.command("frame-back-step")
	}
}

// Only query synchronous properties on release or an explicit frame step.
func (p *player) decodedPosition() bool {
	if p.client == nil {
		return true
	}
	if p.client.GetPropertyString("seeking") == "yes" {
		p.seek.running = true
		return false
	}
	if value, err := p.client.GetProperty("time-pos", mpv.FormatDouble); err == nil {
		p.updatePosition(value)
	}
	return true
}

func (p *player) number(name string) (float64, bool) {
	n, err := strconv.ParseFloat(p.client.GetPropertyString(name), 64)
	return n, err == nil && !math.IsNaN(n) && !math.IsInf(n, 0)
}

func (p *player) geometry() {
	w, _ := p.number("width")
	h, _ := p.number("height")
	if w < 1 || h < 1 {
		return
	}
	rotation, _ := p.number("video-params/rotate")
	p.source = orientedSize(int(w), int(h), int(rotation))
	p.display = p.source
	dw, _ := p.number("dwidth")
	dh, _ := p.number("dheight")
	if dw > 0 && dh > 0 {
		p.display = image.Pt(int(dw), int(dh))
	}
	if fps, ok := p.number("container-fps"); ok && fps > 0 {
		p.fps = fps
	}
}

func (p *player) updatePosition(value any) {
	if pos, ok := value.(float64); ok && !math.IsNaN(pos) {
		p.position = max(0, pos)
	}
}

func clockText(t float64) string {
	ms := int64(math.Round(max(0, t) * 1000))
	return fmt.Sprintf("%02d:%02d:%02d.%03d", ms/3600000, ms/60000%60, ms/1000%60, ms%1000)
}
