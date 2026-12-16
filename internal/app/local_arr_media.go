package app

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/braedonsaunders/ether/internal/collections"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/localmedia/identify"
)

func localArrFile(connection, url string, id int, size int64, minutes int, quality *collections.ArrFileQuality, media *collections.ArrFileMediaInfo) *identify.ArrFile {
	file := &identify.ArrFile{Size: size}
	if id > 0 {
		file.Key = fmt.Sprintf("%x/%d", sha256.Sum256([]byte(connection+"\x00"+url)), id)
	}
	info := &file.Info
	info.Size, info.FileSize = size, size
	info.Estimated, info.StreamListIncomplete = true, true
	video := core.StreamInfo{Type: "video"}
	if quality != nil {
		video.Height = quality.Quality.Resolution
	}
	if media != nil {
		w, h := arrResolution(media)
		if h > 0 {
			video.Width, video.Height = w, h
		}
		video.Codec = arrCodec(media.VideoCodec)
		info.Duration = arrFileRuntime(media.RunTime)
	}
	if info.Duration == 0 && minutes > 0 {
		info.Duration = time.Duration(minutes) * time.Minute
		info.DurationEstimated = true
	}
	if video.Height > 0 || video.Codec != "" {
		info.Streams = append(info.Streams, video)
	}
	if media == nil {
		return file
	}
	audio := arrLanguages(media.AudioLanguages)
	codec := arrCodec(media.AudioCodec)
	if len(audio) == 0 && codec != "" {
		audio = []string{""}
	}
	for i, lang := range audio {
		stream := core.StreamInfo{Index: len(info.Streams), Type: "audio", Language: lang}
		if i == 0 {
			stream.Codec = codec
			channels := int(media.AudioChannels)
			if media.AudioChannels > float64(channels) {
				channels++ // Arr's "5.1" means six channels.
			}
			stream.Channels = channels
		}
		info.Streams = append(info.Streams, stream)
	}
	subs := arrLanguages(media.SubtitleLanguages)
	if len(subs) == 0 {
		subs = arrLanguages(media.Subtitles)
	}
	for _, lang := range subs {
		info.Streams = append(info.Streams, core.StreamInfo{Index: len(info.Streams), Type: "subtitle", Language: lang})
	}
	return file
}

func arrResolution(media *collections.ArrFileMediaInfo) (int, int) {
	if media.Height > 0 {
		return media.Width, media.Height
	}
	raw := strings.ToLower(strings.TrimSpace(media.Resolution))
	for _, separator := range []string{"x", "×", ":"} {
		if width, height, ok := strings.Cut(raw, separator); ok {
			w, _ := strconv.Atoi(strings.TrimSpace(width))
			h, _ := strconv.Atoi(strings.TrimSpace(height))
			return w, h
		}
	}
	h, _ := strconv.Atoi(strings.TrimRight(raw, "pi"))
	return 0, h
}

func arrCodec(raw string) string {
	codec := strings.ToLower(strings.TrimSpace(raw))
	switch codec {
	case "x264", "h.264", "avc":
		return "h264"
	case "x265", "h.265", "h265":
		return "hevc"
	case "e-ac-3", "eac-3", "ddp":
		return "eac3"
	case "ac-3", "dd":
		return "ac3"
	default:
		return codec
	}
}

func arrLanguages(raw json.RawMessage) []string {
	var values []string
	if json.Unmarshal(raw, &values) == nil {
		return values
	}
	var value string
	if json.Unmarshal(raw, &value) != nil {
		return nil
	}
	return strings.FieldsFunc(value, func(r rune) bool { return r == ',' || r == '/' || r == ';' || r == '|' })
}

func arrFileRuntime(raw json.RawMessage) time.Duration {
	var value string
	if json.Unmarshal(raw, &value) != nil {
		value = string(raw)
	}
	parts := strings.Split(strings.TrimSpace(value), ":")
	var seconds float64
	for _, part := range parts {
		n, err := strconv.ParseFloat(part, 64)
		if err != nil || n < 0 {
			return 0
		}
		seconds = seconds*60 + n
	}
	if seconds > 0 && seconds < 86400*365 {
		return time.Duration(seconds * float64(time.Second))
	}
	return 0
}
