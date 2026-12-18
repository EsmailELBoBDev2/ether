package plex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/frontend/kit/homefilter"
	"github.com/braedonsaunders/ether/internal/frontend/kit/lru"
)

// homeSharedEntry carries only shared discovery candidate hubs across a
// client's per-directory Home fan-out, never mixed household recommendation
// rows or authorized wire metadata. Every section filters its own media type
// and visibility before rendering.
type homeSharedEntry struct {
	done      chan struct{}
	seen      map[string]bool
	expires   time.Time
	discovery []frontend.Hub
	err       error
	filter    *homefilter.Snapshot
}

func (s *Server) sharedDiscovery(ctx context.Context, pr *Request, hc frontend.HubContext, directory, pinned string, discoveryCount int) ([]frontend.Hub, *homefilter.Snapshot, error) {
	filter := &homefilter.Snapshot{}
	load := func() ([]frontend.Hub, error) {
		ctx := homefilter.With(ctx, filter)
		var discovery []frontend.Hub
		// The caller attributes candidates to each authorized library block.
		// Filtering here by the default section would lose custom-library titles.
		vis := s.visibilityCtx(ctx)
		vis.SectionFor = nil
		for _, spec := range s.discoveryHubsFor(ctx, pr, discoveryCount, false, vis) {
			discovery = append(discovery, spec.Hub)
		}
		if homeRowsPartial(ctx) {
			return discovery, context.DeadlineExceeded
		}
		return discovery, nil
	}
	if pr.User == nil || hc.ClientID == "" {
		discovery, err := load()
		return discovery, filter, err
	}
	u := pr.User
	key := fmt.Sprintf("%d|%t|%q|%v|%q|%q|%q|%q|%q|%q|%t|%s|%d|%q|%d", u.ID, u.IsOwner, u.MaxContentRating, u.AllowedLibraries, hc.ClientID, hc.SessionID, hc.Product, hc.Platform, hc.Device, hc.Daypart, hc.Weekend, hc.Now.Format("2006-01-02"), discoveryCount, pinned, s.homeRecommendationRevision(u.ID))
	now := time.Now()
	s.homeSharedMu.Lock()
	if s.homeShared == nil {
		s.homeShared = make(map[string]*homeSharedEntry)
	}
	for k, e := range s.homeShared {
		if !e.expires.IsZero() && now.After(e.expires) {
			delete(s.homeShared, k)
		}
	}
	if e := s.homeShared[key]; e != nil && !e.seen[directory] {
		e.seen[directory] = true
		s.homeSharedMu.Unlock()
		select {
		case <-e.done:
			if e.err != nil && ctx.Err() == nil {
				discovery, err := load()
				return discovery, filter, err
			}
			return e.discovery, e.filter, e.err
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		}
	}
	if len(s.homeShared) >= 8 {
		for k := range s.homeShared {
			delete(s.homeShared, k)
			break
		}
	}
	e := &homeSharedEntry{done: make(chan struct{}), seen: map[string]bool{directory: true}, filter: filter}
	s.homeShared[key] = e
	s.homeSharedMu.Unlock()
	completed := false
	defer func() {
		if completed {
			return
		}
		s.homeSharedMu.Lock()
		e.err = errors.New("home discovery build interrupted")
		if s.homeShared[key] == e {
			delete(s.homeShared, key)
		}
		close(e.done)
		s.homeSharedMu.Unlock()
	}()
	discovery, err := load()
	size := 0
	for _, h := range discovery {
		size += len(h.Items)
	}
	cacheable := err == nil && len(discovery) <= 64 && size <= 512
	if cacheable {
		encoded, encodeErr := json.Marshal(discovery)
		cacheable = encodeErr == nil && len(encoded) <= 1<<20
	}
	s.homeSharedMu.Lock()
	e.discovery, e.err = discovery, err
	e.expires = time.Now().Add(10 * time.Second)
	if !cacheable {
		if s.homeShared[key] == e {
			delete(s.homeShared, key)
		}
	}
	close(e.done)
	completed = true
	s.homeSharedMu.Unlock()
	return discovery, filter, err
}

// A hub page still needs the complete candidate selection for cross-row
// deduplication. Concurrent pages can share that selection, then each applies
// current visibility and produces its own wire response.
type hubCandidateKey struct {
	scope, viewerRevision, client, session, kind string
	hard                                         homeStamp
	soft                                         string
	section, count                               int
}

type hubCandidateSnapshot struct {
	hubs  []hubSpec
	until time.Time
	bytes int64
}

func (s *Server) sharedHubCandidates(ctx context.Context, pr *Request, section, count int, kind string, load func(context.Context) ([]hubSpec, error)) ([]hubSpec, error) {
	if pr.User == nil {
		return load(ctx)
	}
	rev, supported, err := s.homeRevision(ctx, pr.User)
	if err != nil || !supported {
		return load(ctx)
	}
	hard, soft := s.homeStamps(ctx, pr, rev, "hubs")
	key := hubCandidateKey{
		scope: s.shelfScopeHash(pr, rev), viewerRevision: rev.Viewer, client: pr.ClientID, session: pr.SessionID,
		hard: hard, soft: soft, section: section, count: count, kind: kind,
	}
	shared, err := s.hubCandidates.Do(ctx, key, func(ctx context.Context) ([]hubSpec, error) {
		if pr.ClientID == "" {
			return load(ctx)
		}

		s.homeSharedMu.Lock()
		if s.hubCandidateCache == nil {
			s.hubCandidateCache = lru.New(lru.Options[hubCandidateKey, hubCandidateSnapshot]{
				MaxEntries: 16, MaxCost: 8 << 20,
				Cost: func(_ hubCandidateKey, v hubCandidateSnapshot) int64 { return v.bytes },
			})
		}
		entry, hit := s.hubCandidateCache.Get(key)
		s.homeSharedMu.Unlock()
		if hit && time.Now().Before(entry.until) {
			return entry.hubs, nil
		}

		hubs, err := load(ctx)
		if err == nil && ctx.Err() == nil && len(hubs) > 0 {
			// The viewer limit can make a fan-out arrive in waves. Keep
			// just enough of the completed candidate set for the next wave.
			if wire, encodeErr := json.Marshal(hubs); encodeErr == nil && len(wire) <= 1<<20 {
				s.homeSharedMu.Lock()
				s.hubCandidateCache.Add(key, hubCandidateSnapshot{
					hubs: hubs, until: time.Now().Add(2 * time.Second), bytes: int64(len(wire)),
				})
				s.homeSharedMu.Unlock()
			}
		}
		return hubs, err
	})
	// Each caller gets its own slices for policy projection and painting.
	hubs := slices.Clone(shared)
	for i := range hubs {
		hubs[i].Items = slices.Clone(hubs[i].Items)
		hubs[i].Backfill = slices.Clone(hubs[i].Backfill)
		hubs[i].Collections = slices.Clone(hubs[i].Collections)
	}
	return hubs, err
}

func (s *Server) sharedRecommendationCandidates(ctx context.Context, pr *Request, sec Section, count int, scoped bool) ([]hubSpec, error) {
	kind := "recommendations"
	if scoped {
		kind = "scoped-recommendations"
	}
	return s.sharedHubCandidates(ctx, pr, sec.ID, count, kind, func(ctx context.Context) ([]hubSpec, error) {
		hc := s.hubContext(pr, sec.ID)
		hc.HomeScoped = scoped
		var hubs []frontend.Hub
		var err error
		if sec.ID == 0 {
			hubs, err = s.recommendHome(ctx, pr, hc, count)
		} else {
			hubs, err = s.recommendSectionFor(ctx, pr, sec, hc, count)
		}
		if err != nil {
			return nil, err
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		out := make([]hubSpec, len(hubs))
		for j, hub := range hubs {
			out[j] = hubSpec{Hub: hub}
		}
		return out, nil
	})
}
