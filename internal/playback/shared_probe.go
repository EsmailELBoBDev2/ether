package playback

import (
	"context"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

// Cross-viewer probe facts. A Play's own probe cache (persistedProbe) is
// keyed by viewer, title, release and payload, so the first play of a
// release by each viewer probed it again. The content-identity cache
// (releaseProbes, release_probes) already holds the facts another viewer's
// play or a version probe found for the same file; Play now starts from
// them when the file size matches.

// noteNativeProbe folds one native probe duration into the running average
// used to estimate what a cached probe saved.
func (m *Manager) noteNativeProbe(d time.Duration) {
	if d <= 0 {
		return
	}
	for {
		old := m.nativeProbeAvg.Load()
		next := int64(d)
		if old > 0 {
			next = old + (int64(d)-old)/4
		}
		if m.nativeProbeAvg.CompareAndSwap(old, next) {
			return
		}
	}
}

// sharedProbeKnown reports whether the in-memory cross-user probe cache
// already holds facts for this payload. Memory only: it runs before a
// warm-up and must not wait on the database.
func (m *Manager) sharedProbeKnown(releaseID string, nzb []byte) bool {
	keys := releaseProbeContentKeys(core.Release{ID: releaseID}, nzb, m.deps.ContentIDOf)
	m.releaseProbeMu.RLock()
	defer m.releaseProbeMu.RUnlock()
	for _, k := range keys {
		if _, ok := m.releaseProbes[k]; ok {
			return true
		}
	}
	return false
}

// sharedReleaseProbe returns the content-identity probe another viewer's
// play (or a version probe) already stored for this release, as starting
// facts for a Play whose own per-viewer probe cache missed. Only facts of
// the exact file being opened are used; per-viewer sidecars are added again
// (needsAugment), as for a fresh probe.
func (m *Manager) sharedReleaseProbe(ctx context.Context, res *core.Resolution, src core.MediaSource) *probeCache {
	if res == nil || res.Release.ID == "" || src == nil || src.Size() <= 0 {
		return nil
	}
	if authored, ok := src.(interface{ AuthoredDuration() time.Duration }); ok && authored.AuthoredDuration() > 0 {
		return nil
	}
	info, ok := m.CachedProbeByKeys(releaseProbeContentKeys(res.Release, res.NZB, m.deps.ContentIDOf))
	if !ok {
		info, ok = m.cachedReleaseProbe(ctx, res.Release)
	}
	if !ok {
		return nil
	}
	facts, ok := persistedProbeFacts(info)
	if !ok || facts.Size != src.Size() {
		return nil
	}
	return &probeCache{releaseID: res.Release.ID, info: facts, nzbHash: nzbHash(res.NZB), needsAugment: true}
}
