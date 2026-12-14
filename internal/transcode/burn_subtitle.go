package transcode

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/subtitles"
)

func (s runSpec) embeddedTextBurn() *core.StreamInfo {
	if !s.Decision.BurnSubtitles || s.Decision.VideoCopy || s.Info.Video() == nil || !s.Features.hasFilter("subtitles") {
		return nil
	}
	sub := findStream(s.Info, s.Decision.SubtitleStream, "subtitle")
	if sub == nil || sub.External || IsImageSubtitle(sub.Codec) {
		return nil
	}
	return sub
}

// prepareTextBurn stages the full track on the title clock. Each restart can
// use it at any seek point without reopening the main input from libass.
func (m *Manager) prepareTextBurn(ctx context.Context, spec *runSpec, ffmpeg, dir, source string, readTimeout time.Duration) error {
	sub := spec.embeddedTextBurn()
	if sub == nil {
		return nil
	}
	format, codec := "ass", "ass"
	switch core.SubtitleCodecName(sub.Codec) {
	case "ass":
		codec = "copy"
	case "subrip":
		format, codec = "srt", "copy"
	}
	if source == "" {
		// Keep opaque, generation-scoped inputs reusable by retries without
		// keeping credential-bearing URLs in the shared cache.
		source = fmt.Sprintf("burn:%x", sha256.Sum256([]byte(spec.Input)))
	}
	key := subtitleCacheKey(source, sub.Codec, sub.Index)
	dir = filepath.Join(dir, fmt.Sprintf("burn-%x", sha256.Sum256([]byte(key))))
	path := filepath.Join(dir, "track."+format)
	for _, candidate := range []string{path, filepath.Join(dir, "track.ass")} {
		if _, err := os.Stat(candidate); err == nil {
			spec.TextBurnPath = candidate
			return nil
		}
	}

	ctx, cancel := context.WithTimeout(WithSubtitleSource(ctx, source), burnPreloadGrace)
	defer cancel()
	data, err := m.extractSubtitleArtifact(ctx, sub.Index, sub.Codec, format, func(ctx context.Context) ([]byte, error) {
		return m.extractBurnSubtitle(ctx, *spec, ffmpeg, sub.Index, format, codec, readTimeout)
	})
	if err != nil {
		return err
	}
	if len(data) == 0 {
		// A selected track may be empty. The SRT demuxer cannot open an
		// empty file, but a valid ASS header renders no cues.
		data = []byte(subtitles.ASSHeader)
		path = filepath.Join(dir, "track.ass")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".track-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, writeErr := f.Write(data)
	closeErr := f.Close()
	if writeErr != nil {
		return writeErr
	}
	if closeErr != nil {
		return closeErr
	}
	if err := os.Rename(f.Name(), path); err != nil {
		return err
	}
	spec.TextBurnPath = path
	return nil
}

func (m *Manager) extractBurnSubtitle(ctx context.Context, spec runSpec, ffmpeg string, index int, format, codec string, readTimeout time.Duration) ([]byte, error) {
	args := []string{"-hide_banner", "-nostdin", "-loglevel", "error", "-xerror"}
	args = append(args, inputSafetyArgs(spec.Input, spec.LiveInput)...)
	httpArgs := httpInputArgs(spec.Input, true)
	if readTimeout > 0 && len(httpArgs) > 0 {
		httpArgs[1] = fmt.Sprint(readTimeout.Microseconds())
	}
	args = append(args, httpArgs...)
	args = appendInputHeaders(args, spec.commandHeaders())
	args = append(args, "-copyts", "-start_at_zero", "-i", spec.Input, "-map", fmt.Sprintf("0:%d", index),
		"-c:s", codec, "-f", format, "pipe:1")
	var data bytes.Buffer
	var stderr tailWriter
	if err := m.runner.Run(ctx, Command{Path: ffmpeg, Args: args, Stdout: &data, Stderr: &stderr}); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("transcode: read subtitles: %w: %s", err, tail(stderr.String(), 300))
	}
	return data.Bytes(), nil
}
