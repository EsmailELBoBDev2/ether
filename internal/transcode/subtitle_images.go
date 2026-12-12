package transcode

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

const ImageSubtitleWindowDuration = 30 * time.Second

var ErrImageSubtitlePending = errors.New("subtitle window is being prepared")

// ImageSubtitleWindow caches bitmap windows alongside the existing text
// artifacts. The first byte is an internal marker so empty windows occupy a
// cache entry too. Only one request extracts a window.
func (m *Manager) ImageSubtitleWindow(ctx context.Context, source string, track core.StreamInfo, start, end time.Duration, open func(context.Context) (string, func() bool, error)) ([]byte, error) {
	key := subtitleCacheKey(source, fmt.Sprintf("bitmap:%s:%d:%d", track.Codec, start, end), track.Index)
	if data, ok := m.subtitles.cached(key); ok {
		return data[1:], nil
	}
	select {
	case m.subtitleSlots() <- struct{}{}:
		defer func() { <-m.subtitleSlots() }()
	default:
		return nil, ErrImageSubtitlePending
	}
	data, err := m.subtitles.extractWindow(ctx, key, func(ctx context.Context, buf *bytes.Buffer) error {
		input, closeInput, err := open(ctx)
		if err != nil {
			return err
		}
		defer closeInput()
		muxer := "sup"
		if core.ImageSubtitleWindowFormat(track.Codec) == "vobsub" {
			// Matroska keeps the DVD palette and packets in one binary file.
			muxer = "matroska"
		}
		// Include preroll so a display set spanning the window boundary can
		// be reconstructed. The output clock remains the normalized source
		// clock, with the input seek offset left in each packet timestamp.
		seek := max(0, start-ImageSubtitleWindowDuration)
		args := []string{"-nostdin", "-v", "error", "-xerror", "-copyts", "-start_at_zero"}
		args = append(args, inputSafetyArgs(input, false)...)
		args = append(args, "-ss", subtitleWindowSeconds(seek), "-t", subtitleWindowSeconds(end-seek), "-i", input,
			"-map", "0:"+strconv.Itoa(track.Index), "-c:s", "copy", "-to", subtitleWindowSeconds(end),
			"-avoid_negative_ts", "disabled", "-f", muxer, "pipe:1")
		buf.WriteByte(0)
		dst := &boundedImageSubtitle{buf: buf}
		if err := m.streamSubtitle(ctx, args, dst); err != nil {
			return err
		}
		if !closeInput() {
			return io.ErrUnexpectedEOF
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return data[1:], nil
}

func subtitleWindowSeconds(value time.Duration) string {
	return strconv.FormatFloat(value.Seconds(), 'f', 6, 64)
}

type boundedImageSubtitle struct {
	buf *bytes.Buffer
}

func (w *boundedImageSubtitle) Write(p []byte) (int, error) {
	if len(p) > subtitleEntryMax-w.buf.Len() {
		return 0, errors.New("subtitle window is too large")
	}
	return w.buf.Write(p)
}
