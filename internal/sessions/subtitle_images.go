package sessions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/transcode"
)

type imageSubtitleExtractor interface {
	ImageSubtitleWindow(context.Context, string, core.StreamInfo, time.Duration, time.Duration, func(context.Context) (string, func() bool, error)) ([]byte, error)
}

type imageSubtitleInput interface {
	ImageSubtitleInput(context.Context, string) (string, func() bool, error)
}

func (b *Broker) offersImageSubtitle(s *brokerSession, track core.StreamInfo, format string) bool {
	_, extractor := b.deps.Transcoder.(imageSubtitleExtractor)
	_, scopedInput := b.deps.Playback.(imageSubtitleInput)
	return extractor && scopedInput && s.public.Protocol == "vela" && !s.live &&
		s.caps.SupportsImageSubtitleWindow(track) && core.ImageSubtitleWindowFormat(track.Codec) == format
}

func imageSubtitleURL(s *brokerSession, ps *core.PlaySession, track core.StreamInfo, format string) string {
	revision := core.SourceRevision(ps)
	if revision == "" {
		return ""
	}
	return fmt.Sprintf("/sessions/media/%s/%s/subtitles/%d.%s?source=%s",
		s.public.ID, s.grant, track.Index, format, url.QueryEscape(revision))
}

func (b *Broker) serveImageSubtitle(w http.ResponseWriter, r *http.Request, s *brokerSession, ps *core.PlaySession, track core.StreamInfo, format string) {
	w.Header().Set("Cache-Control", "no-store")
	revision := core.SourceRevision(ps)
	if revision == "" || r.URL.Query().Get("source") != revision {
		http.NotFound(w, r)
		return
	}
	const window = transcode.ImageSubtitleWindowDuration
	duration := max(0, ps.Info.Duration-ps.SegmentStart)
	// A projected combined title can already carry an episode length.
	if ps.SegmentStart > 0 {
		duration = ps.Info.Duration
	}
	base := imageSubtitleURL(s, ps, track, format)
	if !r.URL.Query().Has("window") {
		width, height := track.Width, track.Height
		if video := ps.Info.Video(); video != nil && (width == 0 || height == 0) {
			width, height = video.Width, video.Height
		}
		extension, mime := "sup", "application/octet-stream"
		if format == "vobsub" {
			extension, mime = "mks", "video/x-matroska"
		}
		imageSubtitleJSON(w, r, http.StatusOK, map[string]any{
			"format": format, "trackId": strconv.Itoa(track.Index), "language": track.Language,
			"forced": track.Forced, "default": track.Default, "width": width, "height": height,
			"windowDurationMs": window.Milliseconds(), "durationMs": duration.Milliseconds(),
			"windowCount":       (duration.Nanoseconds() + window.Nanoseconds() - 1) / window.Nanoseconds(),
			"windowUrlTemplate": base + "&window={window}", "extension": extension, "contentType": mime,
			"timestampOffsetMs": -ps.SegmentStart.Milliseconds(),
		})
		return
	}
	index, err := strconv.ParseInt(r.URL.Query().Get("window"), 10, 32)
	if err != nil || index < 0 || index > int64((1<<63-1)/window)-1 {
		imageSubtitleJSON(w, r, http.StatusBadRequest, map[string]any{"status": "error", "message": "Invalid subtitle window."})
		return
	}
	start := time.Duration(index) * window
	if duration > 0 && start >= duration || ps.SegmentStart < 0 || start > time.Duration(1<<63-1)-window-ps.SegmentStart {
		imageSubtitleJSON(w, r, http.StatusBadRequest, map[string]any{"status": "error", "message": "Invalid subtitle window."})
		return
	}
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	input := b.deps.Playback.InputURL(s.playID)
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	sourceStart := ps.SourcePosition(start)
	sourceEnd := sourceStart + window
	if duration > 0 {
		sourceEnd = min(sourceEnd, ps.SourcePosition(duration))
	}
	raw, err := b.deps.Transcoder.(imageSubtitleExtractor).ImageSubtitleWindow(ctx, revision, track, sourceStart, sourceEnd,
		func(ctx context.Context) (string, func() bool, error) {
			return b.deps.Playback.(imageSubtitleInput).ImageSubtitleInput(ctx, input)
		})
	latest, ok := b.deps.Playback.Session(s.playID)
	if !ok || core.SourceRevision(latest) != revision || b.deps.Playback.InputURL(s.playID) != input {
		http.NotFound(w, r)
		return
	}
	switch {
	case errors.Is(err, transcode.ErrImageSubtitlePending):
		w.Header().Set("Retry-After", "1")
		imageSubtitleJSON(w, r, http.StatusAccepted, map[string]any{"status": "pending", "window": index})
	case err != nil:
		imageSubtitleJSON(w, r, http.StatusBadGateway, map[string]any{"status": "error", "window": index, "message": "This subtitle window could not be loaded."})
	case len(raw) == 0:
		imageSubtitleJSON(w, r, http.StatusOK, map[string]any{"status": "empty", "window": index})
	default:
		mime := "application/octet-stream"
		if format == "vobsub" {
			mime = "video/x-matroska"
		}
		w.Header().Set("Content-Type", mime)
		w.Header().Set("Content-Length", strconv.Itoa(len(raw)))
		_, _ = w.Write(raw)
	}
}

func imageSubtitleJSON(w http.ResponseWriter, r *http.Request, status int, body map[string]any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if r.Method != http.MethodHead {
		_ = json.NewEncoder(w).Encode(body)
	}
}
