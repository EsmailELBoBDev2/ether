package playback

import (
	"context"
	"errors"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

const (
	startupCandidateTimeout = 4 * time.Second
	startupSelectionTimeout = 18 * time.Second
)

func (m *Manager) startupContext(ctx context.Context, caps core.ClientCaps, foreground bool) (context.Context, context.CancelFunc) {
	if !foreground || !boundedStartup(ctx, caps) {
		return context.WithTimeout(ctx, m.opts.PrepareTimeout)
	}
	return context.WithTimeoutCause(ctx, min(m.opts.PrepareTimeout, startupSelectionTimeout), core.ErrPlaybackSourceTimeout)
}

func boundedStartup(ctx context.Context, caps core.ClientCaps) bool {
	return !caps.Download && !caps.OriginalDownload && !core.IsBackgroundAnalysis(ctx)
}

type startupAttemptKey struct{}

type startupAttempt struct {
	phase string
}

func noteStartupPhase(ctx context.Context, phase string) {
	if attempt, ok := ctx.Value(startupAttemptKey{}).(*startupAttempt); ok {
		attempt.phase = phase
	}
}

func startupAttemptContext(ctx context.Context) (context.Context, *startupAttempt, context.CancelFunc) {
	phase := &startupAttempt{phase: "open"}
	attempt, cancel := context.WithTimeoutCause(ctx, startupCandidateTimeout, core.ErrPlaybackSourceTimeout)
	return context.WithValue(attempt, startupAttemptKey{}, phase), phase, cancel
}

func (m *Manager) openInitialGeneration(ctx context.Context, s *session, res *core.Resolution, fallback func(int64) core.MediaInfo, cached *probeCache) (*generation, error) {
	if !boundedStartup(ctx, s.caps) {
		return m.openGenerationRetryDatabase(ctx, s, res, fallback, cached)
	}
	attempt, phase, cancel := startupAttemptContext(ctx)
	defer cancel()
	g, err := m.openGenerationRetryDatabase(attempt, s, res, fallback, cached)
	if !startupAttemptTimedOut(ctx, attempt, err) {
		return g, err
	}
	if g != nil {
		m.dropGeneration(g)
	}
	m.noteSlowStartupSource(s, res, phase.phase)
	return nil, core.ErrPlaybackSourceTimeout
}

func startupAttemptTimedOut(parent, attempt context.Context, err error) bool {
	return parent.Err() == nil && (errors.Is(context.Cause(attempt), core.ErrPlaybackSourceTimeout) ||
		errors.Is(err, context.DeadlineExceeded))
}

func (m *Manager) noteSlowStartupSource(s *session, res *core.Resolution, phase string) {
	if res == nil || res.Release.ID == "" {
		return
	}
	m.log.Info("playback candidate deadline expired", "session", s.id, "release", res.Release.ID, "phase", phase)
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
		release := playbackDeliveryRelease(res, nil)
		m.mu.Lock()
		defer m.mu.Unlock()
		if !m.closed {
			m.wg.Go(func() { observer.ObserveSlowPlaybackSource(s.ident.key, release) })
		}
	}
}
