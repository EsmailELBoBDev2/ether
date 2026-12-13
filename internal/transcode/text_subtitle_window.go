package transcode

import (
	"bytes"
	"context"
	"fmt"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/subtitles"
)

const textSubtitleWindow = 12 * time.Second

// Align extraction by title time so neighboring requests can join a read.
// Include preroll for dialogue spanning the leading segment boundary.
func (s *Session) readTextSubtitleWindow(ctx context.Context, input runSpec, lease core.EncoderInputLease, dir string, index int, from, to, duration time.Duration) ([]subtitles.Cue, error) {
	start := from.Truncate(textSubtitleWindow)
	end := (to + textSubtitleWindow - 1).Truncate(textSubtitleWindow)
	if duration > 0 {
		end = min(end, duration)
	}
	seek := max(0, start-textSubtitleWindow)
	key := fmt.Sprintf("hls-text-window\x00%s\x00%d\x00%d", dir, seek, end)

	// Cancel both a running extraction and a request joining another
	// session's extraction when this playback is retired.
	if s.encoder != nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithCancel(ctx)
		stopped := make(chan struct{})
		go func() {
			defer close(stopped)
			select {
			case <-s.encoder.cancel:
				cancel()
			case <-ctx.Done():
			}
		}()
		defer func() {
			cancel()
			<-stopped
		}()
	}

	raw, err := s.m.subtitles.extract(ctx, key, func(ctx context.Context, buf *bytes.Buffer) error {
		work, err := s.encoder.reserve(1)
		if err != nil {
			return err
		}
		defer work[0].finish()

		select {
		case s.m.subtitleSlots() <- struct{}{}:
			defer func() { <-s.m.subtitleSlots() }()
		case <-ctx.Done():
			return ctx.Err()
		}
		input.Input = backgroundReadURL(input.Input)
		input.InputScopeHeaders, err = encoderScopeHeaders(lease, input.Input)
		if err != nil {
			return err
		}

		args := []string{"-hide_banner", "-nostdin", "-v", "error", "-xerror", "-copyts", "-start_at_zero"}
		args = append(args, inputSafetyArgs(input.Input, false)...)
		args = append(args, httpInputArgs(input.Input, false)...)
		args = appendInputHeaders(args, input.commandHeaders())
		args = append(args, "-ss", subtitleWindowSeconds(seek), "-t", subtitleWindowSeconds(end-seek),
			"-i", input.Input, "-map", fmt.Sprintf("0:%d", index), "-to", subtitleWindowSeconds(end),
			"-c:s", "ass", "-f", "ass", "-ignore_readorder", "1", "-avoid_negative_ts", "disabled", "pipe:1")
		// A successful window with no cues is still complete and cacheable.
		buf.WriteByte(0)
		var stderr tailWriter
		err = s.m.runSubtitleStream(ctx, args, &boundedImageSubtitle{buf: buf}, &stderr)
		return redactScopedCommandError(err, input)
	})
	if err != nil {
		return nil, err
	}
	// ParseASS reports an error when every cue is empty or a drawing.
	// A clean extractor exit proves coverage even for those windows.
	cues, _ := subtitles.ParseASS(string(raw[1:]))
	return cues, nil
}
