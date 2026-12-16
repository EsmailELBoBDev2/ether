package availability

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"time"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
)

type visibilityEntry struct {
	at      time.Time
	visible bool
}

// A short local memo keeps repeated artwork/shelf checks inexpensive while
// browse/rows/search query availability_gate directly in SQL. Opening a gate
// clears this memo immediately.
func (s *Service) FilterDiscovery(ctx context.Context, items []core.Title) []core.Title {
	return s.FilterDiscoveryAtRevision(ctx, items, "")
}

// FilterDiscoveryAtRevision partitions the short-lived memo by a committed
// gate revision when the caller has one, including writes by another node.
func (s *Service) FilterDiscoveryAtRevision(ctx context.Context, items []core.Title, revision string) []core.Title {
	if len(items) == 0 {
		return items
	}
	if scope, scoped := core.LibraryVisibilityScope(ctx); scoped &&
		len(scope.CatalogueSources) == 1 &&
		(core.IsArrCatalogueSource(scope.CatalogueSources[0]) || core.IsLocalCatalogueSource(scope.CatalogueSources[0])) {
		out := make([]core.Title, len(items))
		copy(out, items)
		return out
	}
	snap := s.snapshotFor(ctx)
	for _, t := range items {
		if snap.needsEvidence(t) {
			return s.filterDiscoverySnapshotAtRevision(ctx, items, snap, revision)
		}
	}
	out := make([]core.Title, len(items))
	copy(out, items)
	return out
}

func (s *Service) filterDiscoverySnapshot(ctx context.Context, items []core.Title, input discoverySnapshot) []core.Title {
	return s.filterDiscoverySnapshotAtRevision(ctx, items, input, "")
}

func (s *Service) filterDiscoverySnapshotAtRevision(ctx context.Context, items []core.Title, input discoverySnapshot, gateRevision string) []core.Title {
	now := input.now
	keys := make(map[core.RatingKey]string)
	allowed := map[core.RatingKey]bool{}
	var pending []core.Title
	policy := fmt.Sprintf("%s:%s:%+v:%t:%t:%s", input.gatePolicy, input.policy, input.availability, core.PublishedAvailability(ctx), input.tvFeed, gateRevision)
	var candidates []core.Title
	for _, t := range items {
		pinned := !t.Adult && s.hasPlaybackPin(t.Key) && (t.Type != core.TypeShow || !input.usesReleaseDate(core.TypeEpisode))
		if pinned || input.upcomingMovie(t) || !input.needsEvidence(t) {
			allowed[t.Key] = true
			continue
		}
		if _, seen := keys[t.Key]; seen {
			continue
		}
		raw, _ := json.Marshal(t)
		key := fmt.Sprintf("%s:%x", policy, sha256.Sum256(raw))
		keys[t.Key] = key
		candidates = append(candidates, t)
	}
	// The title digest and release-policy checks can be expensive for a
	// large candidate pool. Only the map lookup needs the service lock.
	s.visibilityMu.Lock()
	revision := s.visibilityRevision
	for _, t := range candidates {
		if e, ok := s.visibilityCache[keys[t.Key]]; ok && now.Sub(e.at) < 15*time.Second && !now.Before(e.at) {
			allowed[t.Key] = e.visible
		} else {
			pending = append(pending, t)
		}
	}
	s.visibilityMu.Unlock()
	if len(pending) > 0 {
		for _, t := range s.filterDiscovery(ctx, pending, input) {
			allowed[t.Key] = true
		}
		s.visibilityMu.Lock()
		if ctx.Err() == nil && revision == s.visibilityRevision {
			if s.visibilityCache == nil || len(s.visibilityCache)+len(pending) > 8192 {
				s.visibilityCache = map[string]visibilityEntry{}
			}
			for _, t := range pending {
				s.visibilityCache[keys[t.Key]] = visibilityEntry{now, allowed[t.Key]}
			}
		}
		s.visibilityMu.Unlock()
	}
	out := make([]core.Title, 0, len(items))
	for _, t := range items {
		if allowed[t.Key] {
			out = append(out, t)
		}
	}
	return out
}

func (s *Service) clearVisibility() {
	s.visibilityMu.Lock()
	s.visibilityRevision++
	s.visibilityCache = nil
	s.visibilityMu.Unlock()
}

// InvalidateTitleMatches drops remembered visibility after bindings move.
func (s *Service) InvalidateTitleMatches() { s.gateChanged() }

// PublishedVisibilityGeneration tracks changes to the gate consumed by indexed
// client pages. Legacy databases still use the observation-based matcher.
func (s *Service) PublishedVisibilityGeneration() uint64 {
	if !s.hasGateTable {
		return s.VisibilityGeneration()
	}
	s.visibilityMu.Lock()
	pending := false
	for _, seed := range s.gateSeeds {
		if !seed.complete {
			pending = true
			break
		}
	}
	s.visibilityMu.Unlock()
	// During seeding, indexed reads can still use provisional observations.
	if pending {
		policy := s.currentGatePolicy()
		s.visibilityMu.Lock()
		defer s.visibilityMu.Unlock()
		if seed, ok := s.gateSeeds[policy]; ok && !seed.complete {
			return s.visibilityRevision<<1 | 1
		}
	}
	return s.gateRev.Load() << 1
}

// SectionHubGateFallback tracks visibility changes outside the published gate.
func (s *Service) SectionHubGateFallback() uint64 {
	if gen := s.PublishedVisibilityGeneration(); !s.hasGateTable || gen&1 != 0 {
		return gen
	}
	return 0
}

// FilterDiscoveryCurrent bypasses node-local visibility and resolver memos for
// one bounded policy preflight batch. It performs no provider lookup.
func (s *Service) FilterDiscoveryCurrent(ctx context.Context, items []core.Title) []core.Title {
	return s.filterDiscovery(ctx, items, s.discoverySnapshot())
}

// JudgedOnFacts returns, for one request, whether FilterDiscovery judges a
// title on its facts: one inside the evidence window, whose releases are
// matched against its names, genres, keywords, countries and directors. A
// caller holding partial titles passes those in full.
func (s *Service) JudgedOnFacts(ctx context.Context) func(core.Title) bool {
	snap := s.snapshotFor(ctx)
	return func(t core.Title) bool {
		// Digital-mode movies use indexed home-date evidence exclusively.
		// Their genres, names and credits cannot affect this decision. Old
		// read-only schemas still run the legacy release matcher.
		if s.hasGateTable && t.Type == core.TypeMovie && snap.availability.ModeFor(hiddenMovies) == config.ModeDigital {
			return false
		}
		return !snap.upcomingMovie(t) && snap.needsEvidence(t)
	}
}

// VisibilityGeneration changes when playable evidence is invalidated.
func (s *Service) VisibilityGeneration() uint64 {
	s.visibilityMu.Lock()
	defer s.visibilityMu.Unlock()
	return s.visibilityRevision
}
