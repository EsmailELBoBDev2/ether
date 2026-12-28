package playback

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/nzb"
	"github.com/braedonsaunders/ether/internal/releasehealth"
)

// payloadIdentity extracts exact payload/content identity keys from res
// while omitting Name, so SameReleaseContent skips identical NZB/payload
// mirrors across indexers without blocking an independent healthy repost that
// shares the same scene release name.
func payloadIdentity(res *core.Resolution) core.Release {
	if res == nil {
		return core.Release{}
	}
	rel := core.Release{
		ID:         res.Release.ID,
		ContentID:  res.Release.EffectiveContentID(),
		InfoHash:   res.Release.InfoHash,
		SourceHash: res.Release.SourceHash,
		StreamURL:  res.Release.StreamURL,
		GUID:       res.Release.GUID,
		Indexer:    res.Release.Indexer,
	}
	if len(res.NZB) > 0 {
		if rel.SourceHash == "" {
			rel.SourceHash = fmt.Sprintf("%x", sha256.Sum256(res.NZB))
		}
		if rel.ContentID == "" {
			if cid := nzb.ContentID(res.NZB); cid != "" {
				rel.ContentID = cid
			}
		}
	}
	return rel
}

func excludedResolution(exclusions core.ReleaseExclusions, res *core.Resolution) bool {
	return exclusions.Match(res.Release) != core.ReleaseNotExcluded ||
		exclusions.HasContent() && exclusions.MatchesContent(payloadIdentity(res))
}

// sourceSelectionExclusions keeps earlier attempts out of discovery and alternate opens.
func (m *Manager) sourceSelectionExclusions(ctx context.Context, req core.ResolveRequest, key core.RatingKey, ownerPreference string) core.ResolveRequest {
	m.mu.Lock()
	defer m.mu.Unlock()
	req.Exclude = append(slices.Clone(req.Exclude), core.TriedVersions(ctx)...)
	for id := range m.openFailures[key] {
		if id != ownerPreference && !slices.Contains(req.Exclude, id) {
			req.Exclude = append(req.Exclude, id)
		}
	}
	return req
}

// A cancelable child (such as a race against a warm open) can report Canceled
// when the underlying startup clock expires. Its cause preserves the event.
func playbackAttemptTimedOut(ctx context.Context) bool {
	return errors.Is(ctx.Err(), context.DeadlineExceeded) ||
		errors.Is(context.Cause(ctx), core.ErrPlaybackSourceTimeout) ||
		errors.Is(context.Cause(ctx), context.DeadlineExceeded)
}

func invalidatesWarmPick(err error, fromResume bool) bool {
	if err == nil || permanentSourceFailure(err) || errors.Is(err, core.ErrPlaybackSourceArriving) || errors.Is(err, core.ErrSourceResting) {
		return false
	}
	if errors.Is(err, core.ErrPlaybackSourceTimeout) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	// A saved source can fail quickly on resume. Keep the cached selection
	// unless its open actually timed out.
	if fromResume || !core.SourceRetryAt(err).IsZero() {
		return false
	}
	var mismatch *runtimeMismatchError
	if errors.As(err, &mismatch) || isPlaybackFileFailure(err) || errors.Is(err, errChannelSourceLimit) ||
		errors.Is(err, context.Canceled) ||
		errors.Is(err, core.ErrLocalRootOffline) ||
		errors.Is(err, releasehealth.ErrBlocked) ||
		errors.Is(err, core.ErrVersionUnavailable) ||
		errors.Is(err, core.ErrReleaseIdentity) ||
		errors.Is(err, core.ErrNotCached) ||
		errors.Is(err, core.ErrStreamLimit) ||
		errors.Is(err, core.ErrPreparing) ||
		errors.Is(err, core.ErrDownloadQueued) ||
		errors.Is(err, core.ErrDownloadLimit) ||
		errors.Is(err, core.ErrDownloadRefused) ||
		transientDatabaseOpen(err) {
		return false
	}
	return true
}

// A failed open can invalidate a cached success. It never excludes a future pick.
// noteUnansweredStart also reports an exact choice that timed out before opening.
func (m *Manager) noteTransientAttemptFailure(key core.RatingKey, _ *core.Title, res *core.Resolution, _ error) {
	m.forgetWarmPick(key, res)
}

func (m *Manager) forgetWarmPick(key core.RatingKey, res *core.Resolution) {
	if res == nil || res.Release.ID == "" || core.IsExplicitVersionSlotSelector(res.Release.ID) {
		return
	}
	content := payloadIdentity(res)
	if forgetter, ok := m.deps.Resolver.(interface {
		ForgetTransientPick(core.RatingKey, core.Release)
	}); ok {
		forgetter.ForgetTransientPick(key, content)
	}
}

func (m *Manager) recordPreferenceFallback(ctx context.Context, s *session, played, reason string) {
	if observer, ok := m.deps.Resolver.(core.PreferenceFallbackObserver); ok {
		observer.RecordPreferenceFallback(ctx, core.ResolveRequest{Title: s.title, Prefer: s.prefer}, played, reason)
	}
}

// titleHasBroken reports that a copy of the title could not be read.
func (m *Manager) titleHasBroken(key core.RatingKey) bool {
	_, broken := m.doubtOldChecks(context.Background(), key)
	return broken
}

// NoteReleaseSilent ends a queue open that still has not sent anything.
func (m *Manager) NoteReleaseSilent(user *core.User, key core.RatingKey, caps core.ClientCaps, release core.Release) {
	m.forgetWarmPick(key, &core.Resolution{Release: release})
	if user == nil || caps.ClientID == "" {
		return
	}
	id := identity{userID: user.ID, clientID: caps.ClientID, key: key, surface: m.playbackSurface(string(caps.Protocol)), variant: release.ID, exact: true}
	m.mu.Lock()
	defer m.mu.Unlock()
	e := m.warm[id]
	if e == nil || !e.arrival.nothingRead(time.Now()) {
		return
	}
	select {
	case <-e.done:
	default:
		m.removeWarmLocked(id)
		e.cancelOpening()
	}
}

// dropSilentFlights ends the opens of the title that everybody left and that read nothing.
// They would go on for a while in case somebody asks again, and hold the connections the
// good copy needs.
func (m *Manager) dropSilentFlights(key core.RatingKey) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for fk, f := range m.flights {
		if fk.id.key == key && f.waiters == 0 && !f.detached && f.fallbackWaiters == 0 && f.arrival != nil && f.arrival.nothingRead(time.Now()) {
			m.cancelFlightLocked(fk, f)
		}
	}
}

// doubtOldChecks lets only checks count that ran after a copy of the title turned out to
// be broken. It reports whether one did.
func (m *Manager) doubtOldChecks(ctx context.Context, key core.RatingKey) (context.Context, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.openFailures[key]) == 0 {
		return ctx, false
	}
	return core.WithHealthSince(ctx, m.brokenAt[key]), true
}

// ForgetCopyFailures opens copies again that could not be read before and count as
// whole now: those of the given releases, or all for nil.
func (m *Manager) ForgetCopyFailures(releases []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if releases == nil {
		clear(m.openFailures)
		clear(m.brokenAt)
		return
	}
	for _, failed := range m.openFailures {
		for _, id := range releases {
			delete(failed, id)
		}
	}
}
