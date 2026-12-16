package playback

import (
	"context"
	"errors"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

const startupCandidateTimeout = 4 * time.Second

func (m *Manager) openInitialGeneration(ctx context.Context, s *session, res *core.Resolution, fallback func(int64) core.MediaInfo, cached *probeCache) (*generation, error) {
	if s.caps.Download || s.caps.OriginalDownload || core.IsBackgroundAnalysis(ctx) {
		return m.openGenerationRetryDatabase(ctx, s, res, fallback, cached)
	}
	attempt, cancel := context.WithTimeoutCause(ctx, startupCandidateTimeout, core.ErrPlaybackSourceTimeout)
	defer cancel()
	g, err := m.openGenerationRetryDatabase(attempt, s, res, fallback, cached)
	if !errors.Is(context.Cause(attempt), core.ErrPlaybackSourceTimeout) || ctx.Err() != nil {
		return g, err
	}
	if g != nil {
		m.dropGeneration(g)
	}
	m.noteSlowStartupSource(s, res)
	return nil, core.ErrPlaybackSourceTimeout
}

func (m *Manager) noteSlowStartupSource(s *session, res *core.Resolution) {
	if res == nil || res.Release.ID == "" {
		return
	}
	m.recordTimeline(s, TimelineEvent{
		Kind:    "candidate",
		Level:   "warn",
		Failing: true,
		Message: "Candidate failed: " + releaseLabel(res.Release),
		Detail:  core.CopyCheckTimeoutMessage,
	})
	if observer, ok := m.deps.Resolver.(core.PlaybackSourceSpeedObserver); ok {
		// The current selection already excludes the candidate. Persist the
		// routing hint without adding a database wait to the next open.
		go observer.ObserveSlowPlaybackSource(s.ident.key, playbackDeliveryRelease(res, nil))
	}
}
