package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

type exportRequest struct {
	input, output string
	original      os.FileInfo // snapshot from when the recording was opened
	source        image.Point
	crop          image.Rectangle
	duration      float64 // original recording
	parts         []span  // ordered source intervals, including a single trim
	mute          bool
}

// The outer limits include removed gaps. Only spanDuration(parts) gives the
// length of the result. Call these helpers after validating the selection.
func (r exportRequest) start() float64 { return r.parts[0].from }
func (r exportRequest) end() float64   { return r.parts[len(r.parts)-1].to }
func (r exportRequest) trimmed() bool {
	return len(r.parts) > 1 || r.start() > 0 || r.end() < r.duration
}

func (r exportRequest) cropped() bool { return r.crop != (image.Rectangle{Max: r.source}) }

func (r exportRequest) validate() error {
	formats := exportFormats(r.input)
	if len(formats) == 0 {
		return errors.New("Выбери запись " + inputFormatLabel)
	}
	if !slices.Contains(formats, strings.ToLower(filepath.Ext(r.output))) {
		return errors.New("Сохранить можно только в исходном формате или в MP4")
	}
	if len(r.parts) == 0 || !(r.duration > 0) || math.IsInf(r.duration, 0) {
		return errors.New("Укажи начало и конец фрагмента")
	}
	var previousEnd float64
	for _, part := range r.parts {
		if !(previousEnd <= part.from && part.from < part.to && part.to <= r.duration) {
			return errors.New("Проверь порядок и длительность фрагментов")
		}
		previousEnd = part.to
	}
	if r.crop.Empty() || !r.crop.In(image.Rectangle{Max: r.source}) {
		return errors.New("Область обрезки выходит за границы кадра")
	}
	return checkOutputPath(r.output)
}

type mediaTools struct{ ffmpeg, probe string }

// Resolve both tools once before opening the save dialog. Do not search PATH.
func findMediaTools(dir string) (mediaTools, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return mediaTools{}, errors.New("Не удалось определить папку " + appName)
	}
	t := mediaTools{filepath.Join(dir, "ffmpeg.exe"), filepath.Join(dir, "ffprobe.exe")}
	for _, path := range []string{t.ffmpeg, t.probe} {
		if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() {
			return mediaTools{}, errors.New("Помести ffmpeg.exe и ffprobe.exe рядом с " + appName + ".exe")
		}
	}
	return t, nil
}

func (r exportPlan) arguments() []string {
	seconds := func(n float64) string { return strconv.FormatFloat(n, 'f', 6, 64) }
	var args []string
	if r.start() > 0 {
		// During transcoding FFmpeg decodes from the previous seek point
		// and discards frames before the user's timestamp.
		args = append(args, "-ss", seconds(r.start()))
	}
	args = append(args, "-i", r.input)
	if r.end() < r.duration {
		args = append(args, "-t", seconds(r.end()-r.start()))
	}
	args = append(args, "-map", "0:V:0")
	if r.copyVideo {
		args = append(args, "-c:v", streamCopy)
	} else {
		if filters := r.videoFilters(); filters != "" {
			args = append(args, "-vf", filters)
		}
		args = append(args, r.encodeVideo()...)
	}
	args = append(args, r.audioArgs()...)
	if r.trimmed() {
		for i, track := range r.audio {
			if track.encoder == streamCopy {
				args = append(args, "-bsf:a:"+strconv.Itoa(i), r.audioPacketFilter())
			}
		}
	}
	return args
}

// Input -ss can leave preroll from the preceding keyframe in copied audio.
// Drop whole packets outside the clip, retaining the packet at the cut for
// decoder priming. amount=0 leaves the payload intact. Only the duration
// metadata of the last packet is shortened, in each track's own time base.
func (r exportRequest) audioPacketFilter() string {
	drop := "lt(pts+duration,0)"
	if r.end() >= r.duration {
		return "noise=amount=0:drop='" + drop + "'"
	}
	d := strconv.FormatFloat(r.end()-r.start(), 'f', 6, 64)
	return "noise=amount=0:drop='" + drop + "+gte(pts,round(" + d + "/tb))'," +
		"setts=duration='min(DURATION,round(" + d + "/TB)-PTS)'"
}

func (r exportPlan) videoFilters() string {
	s := r.src.video
	if r.aviInput() && s.BFrames > 0 {
		// AVI only provides decode times. Start the encoded stream on the
		// first displayed frame instead of the decoder's reorder delay.
		return strings.TrimSuffix("setpts=PTS-STARTPTS,"+r.cropFilters(s), ",")
	}
	return r.cropFilters(s)
}

func (r exportRequest) cropFilters(s mediaStream) string {
	rect := r.crop
	filters := []string{}
	// Subsampled chroma cannot always represent odd widths or origins.
	// Convert before cropping so even a one-pixel shift is respected.
	if r.cropped() {
		oddX := (rect.Min.X|rect.Dx())&1 != 0
		oddY := (rect.Min.Y|rect.Dy())&1 != 0
		if (strings.Contains(s.Pixels, "420") && (oddX || oddY)) || (strings.Contains(s.Pixels, "422") && oddX) {
			pixels := "yuv444p"
			if strings.Contains(s.Pixels, "10") {
				pixels += "10le"
			} else if strings.Contains(s.Pixels, "12") {
				pixels += "12le"
			}
			filters = append(filters, "format="+pixels)
		}
		filters = append(filters, fmt.Sprintf("crop=w=%d:h=%d:x=%d:y=%d:exact=1", rect.Dx(), rect.Dy(), rect.Min.X, rect.Min.Y))
		// If only the origin is odd, the original output sampling still fits.
		if len(filters) > 1 && rect.Dx()%2 == 0 && (rect.Dy()%2 == 0 || strings.Contains(s.Pixels, "422")) {
			filters = append(filters, "format="+s.Pixels)
		}
	}
	return strings.Join(filters, ",")
}

func (r exportPlan) encodeVideo() []string {
	args := []string{"-fps_mode:v", "passthrough", "-enc_time_base:v", "demux", "-crf", "8"}
	// AVI has no separate presentation timestamps for reordered frames.
	if strings.EqualFold(filepath.Ext(r.output), ".avi") {
		args = append(args, "-bf:v", "0")
	}
	switch r.src.video.Codec {
	case "hevc":
		return append(args, "-c:v", "libx265", "-preset", "fast")
	case "av1":
		return append(args, "-c:v", "libaom-av1", "-cpu-used", "6", "-row-mt", "1", "-b:v", "0")
	default:
		return append(args, "-c:v", "libx264", "-preset", "fast")
	}
}

func (t mediaTools) runExport(ctx context.Context, r exportRequest, progress func(float64)) error {
	if err := r.validate(); err != nil {
		return err
	}
	if err := r.verifySource(); err != nil {
		return err
	}
	src, err := t.inspect(ctx, r.input)
	if err != nil {
		return err
	}
	if src.frameSize() != r.source {
		return errors.New("Размер исходника изменился. Открой запись заново")
	}
	plan, err := t.planExport(ctx, r, src)
	if err != nil {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(r.output), ".monto-*"+filepath.Ext(r.output))
	if err != nil {
		return errors.New("Не удалось создать файл. Проверь доступ к папке")
	}
	temp := file.Name()
	defer os.Remove(temp)
	if err := file.Close(); err != nil {
		return err
	}
	if err := t.encodeChecked(ctx, plan, temp, progress); err != nil {
		return err
	}
	if err := r.verifySource(); err != nil {
		return err
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err = publishFile(temp, r.output); err != nil {
		return errors.New("Не удалось сохранить результат. Проверь имя и доступ к папке")
	}
	progress(1)
	return nil
}

func (t mediaTools) encodeChecked(ctx context.Context, plan exportPlan, temp string, progress func(float64)) error {
	var last float64
	report := func(n float64) {
		if n > last {
			last = n
			progress(n)
		}
	}
	for {
		err := t.encode(ctx, plan, temp, report)
		if err == nil {
			var result mediaInfo
			result, err = t.inspect(ctx, temp)
			if err == nil {
				err = plan.checkResult(result)
			}
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err == nil || plan.inputList == "" {
			return err
		}
		// If this demuxer cannot seek reliably, retry once with the
		// continuous input and the same cuts. Never retry a changed file.
		if err := plan.verifySource(); err != nil {
			return err
		}
		plan.inputList = ""
	}
}

func (t mediaTools) encode(ctx context.Context, plan exportPlan, temp string, progress func(float64)) error {
	args := []string{"-hide_banner", "-nostdin", "-loglevel", "error", "-xerror", "-nostats", "-progress", "pipe:1", "-stats_period", "0.15"}
	duration := spanDuration(plan.parts)
	// With AVI's coarse clock even a single input -ss can round down to
	// the previous frame. Use the same timestamp selection as for joins.
	if len(plan.parts) > 1 || plan.aviInput() && plan.trimmed() {
		// Copied audio reports progress on the input clock, before the
		// bitstream filters discard and shift packets at the joins.
		for _, track := range plan.audio {
			if track.encoder == streamCopy {
				duration = plan.end() - plan.joinSeek()
				break
			}
		}
		dir, err := os.MkdirTemp("", "monto-join-*")
		if err != nil {
			return err
		}
		defer os.RemoveAll(dir)
		join, err := plan.joinArguments(dir)
		if err != nil {
			return err
		}
		args = append(args, join...)
	} else {
		args = append(args, plan.arguments()...)
	}
	args = append(args, plan.videoTiming()...)
	// Only our private, newly created temporary file may be overwritten.
	args = append(args, "-abort_on", "empty_output_stream", "-y", temp)
	return t.runFFmpeg(ctx, args, duration, plan.expectedFrames(), progress)
}

func (t mediaTools) runFFmpeg(ctx context.Context, args []string, duration float64, wantFrames int64, progress func(float64)) error {
	cmd := mediaCommand(ctx, t.ffmpeg, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err = cmd.Start(); err != nil {
		return errors.New("Не удалось запустить ffmpeg.exe")
	}
	scanner := bufio.NewScanner(out)
	var frames int64
	for scanner.Scan() {
		line := scanner.Text()
		if wantFrames > 0 {
			// With sparse reads the input clock jumps across the removed
			// material. Report actual pictures encoded instead.
			if val, ok := strings.CutPrefix(line, "frame="); ok {
				frames, _ = strconv.ParseInt(strings.TrimSpace(val), 10, 64)
				progress(min(0.99, float64(frames)/float64(wantFrames)))
			}
			continue
		}
		val, ok := strings.CutPrefix(line, "out_time_us=")
		if !ok {
			continue
		}
		us, err := strconv.ParseInt(val, 10, 64)
		if err != nil {
			continue
		}
		progress(min(0.99, float64(us)/1e6/duration))
	}
	if scanner.Err() != nil {
		_ = out.Close()
	}
	err = cmd.Wait()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil || scanner.Err() != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			return errors.New("Ошибка FFmpeg при экспорте")
		}
		first, _, _ := strings.Cut(msg, "\n")
		return fmt.Errorf("Ошибка FFmpeg · %s", first)
	}
	if wantFrames > 0 && frames != wantFrames {
		return fmt.Errorf("Экспортировано %d кадров из %d", frames, wantFrames)
	}
	return nil
}
