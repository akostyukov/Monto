package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"math"
	"os"
	"strconv"
)

// Stat the open handle. On Windows this captures the file ID immediately,
// even if the name later points at another file with identical timestamps.
func recordingInfo(path string) (os.FileInfo, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, errors.New("Не удалось открыть запись. Проверь путь и доступ к файлу")
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil, errors.New("Не удалось прочитать данные файла")
	}
	return info, nil
}

func (r *exportRequest) verifySource() error {
	current, err := recordingInfo(r.input)
	if err != nil {
		return err
	}
	if r.original == nil {
		r.original = current
	} else if !os.SameFile(r.original, current) || r.original.Size() != current.Size() ||
		!r.original.ModTime().Equal(current.ModTime()) {
		return errors.New("Исходный файл изменился. Открой запись заново")
	}
	return nil
}

type mediaStream struct {
	Type                    string  `json:"codec_type"`
	Codec                   string  `json:"codec_name"`
	Pixels                  string  `json:"pix_fmt"`
	Rate                    string  `json:"avg_frame_rate"`
	BaseRate                string  `json:"r_frame_rate"`
	TimeBase                string  `json:"time_base"`
	BFrames                 int     `json:"has_b_frames"`
	StartTime               string  `json:"start_time"`
	Duration                float64 `json:"duration,string"`
	SampleRate              string  `json:"sample_rate"`
	Width, Height, Channels int
	Disposition             struct {
		Picture int `json:"attached_pic"`
	}
}

type mediaInfo struct {
	video     mediaStream
	audio     []mediaStream
	startTime string
	duration  float64
	rotation  int
}

func (s mediaInfo) trackStart(track mediaStream) (float64, bool) {
	first, err := strconv.ParseFloat(track.StartTime, 64)
	base, baseErr := strconv.ParseFloat(s.startTime, 64)
	if err != nil || baseErr != nil || math.IsNaN(first-base) || math.IsInf(first-base, 0) {
		return 0, false
	}
	return first - base, true
}

func (s mediaInfo) frameSize() image.Point {
	return orientedSize(s.video.Width, s.video.Height, s.rotation)
}

func (t mediaTools) inspect(ctx context.Context, path string) (mediaInfo, error) {
	var data struct {
		Streams []struct {
			mediaStream
			Tags     struct{ Duration string }
			SideData []struct{ Rotation int } `json:"side_data_list"`
		}
		Format struct {
			StartTime string  `json:"start_time"`
			Duration  float64 `json:"duration,string"`
		}
	}
	var info mediaInfo
	cmd := mediaCommand(ctx, t.probe, "-v", "error", "-show_entries",
		"stream=codec_type,codec_name,pix_fmt,width,height,channels,avg_frame_rate,r_frame_rate,time_base,has_b_frames,start_time,duration,sample_rate:"+
			"stream_disposition=attached_pic:stream_side_data=rotation:stream_tags=duration:format=start_time,duration",
		"-of", "json", "-i", path)
	buf, err := cmd.Output()
	if ctx.Err() != nil {
		return info, ctx.Err()
	}
	if err != nil || json.Unmarshal(buf, &data) != nil {
		return info, errors.New("FFprobe не смог прочитать параметры видео")
	}
	info.startTime, info.duration = data.Format.StartTime, data.Format.Duration
	for _, s := range data.Streams {
		if s.Type == "video" && s.Disposition.Picture == 0 && info.video.Width == 0 {
			info.video = s.mediaStream
			// Matroska often stores the end timestamp in a DURATION
			// tag instead of a numeric per-stream duration.
			if s.Duration == 0 && s.Tags.Duration != "" {
				var h, m int
				var sec float64
				if _, err := fmt.Sscanf(s.Tags.Duration, "%d:%d:%f", &h, &m, &sec); err == nil {
					start, _ := strconv.ParseFloat(s.StartTime, 64)
					info.video.Duration = float64(h)*3600 + float64(m)*60 + sec - start
				}
			}
			for _, side := range s.SideData {
				if side.Rotation != 0 {
					info.rotation = side.Rotation
				}
			}
		}
		if s.Type == "audio" {
			info.audio = append(info.audio, s.mediaStream)
		}
	}
	if info.video.Width == 0 {
		return info, errors.New("В файле нет видеодорожки")
	}
	return info, nil
}

func (p exportPlan) checkResult(result mediaInfo) error {
	if result.frameSize() != p.crop.Size() || len(result.audio) != len(p.audio) {
		return errors.New("У результата неверный размер кадра или количество аудиодорожек")
	}
	if p.copyVideo && result.video.Codec != p.src.video.Codec {
		return errors.New("При копировании изменился видеокодек")
	}
	for i, a := range result.audio {
		track := p.audio[i]
		if a.Codec != track.outputCodec() || a.Channels != track.source.Channels {
			return errors.New("У результата изменился кодек аудио или количество каналов")
		}
	}
	return p.checkDuration(result)
}

// Compare the video timeline, so a delayed track or AAC padding cannot
// hide a truncated video. Fall back to the container when the stream has
// no duration. A container clock can include an extra audio packet.
func (p exportPlan) checkDuration(result mediaInfo) error {
	got := result.video.Duration
	if got <= 0 {
		got = result.duration
	}
	if !(got > 0) || math.IsInf(got, 0) {
		return errors.New("Не удалось проверить длительность результата")
	}
	parts := p.parts
	if len(parts) > 1 {
		parts = p.joinClock(p.src).parts
	}
	v := p.src.video
	length := spanDuration(parts)
	want := length
	if v.Duration > 0 && result.video.Duration > 0 {
		// A camera can start or stop recording video before the audio.
		start, _ := p.src.trackStart(v)
		want = 0
		for _, part := range parts {
			want += max(0, min(part.to, start+v.Duration)-max(part.from, start))
		}
	}
	// Allow rounding at both frame boundaries and audio packet edges.
	tolerance := 0.25
	if fps := streamRatio(v.Rate); fps > 0 {
		if v.Rate == v.BaseRate {
			tolerance = 0.08
		}
		tolerance = max(tolerance, 3/fps)
	}
	if math.Abs(got-want) > tolerance {
		return fmt.Errorf("Длительность видео %s не совпадает с ожидаемой %s", clockText(got), clockText(want))
	}
	// A correctly trimmed video stream can still have an untrimmed
	// audio tail. Check the container against the entire selection.
	if p.trimmed() && result.duration > length+tolerance {
		return errors.New("Длительность сохранённого файла превышает длину фрагмента")
	}
	return nil
}
