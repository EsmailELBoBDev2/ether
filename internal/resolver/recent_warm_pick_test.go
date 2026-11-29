package resolver

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

func TestPlayReusesEligibleRecentWarmPick(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*Service, *fakeClock, *core.ResolveRequest) error
	}{
		{name: "same viewer and client"},
		{name: "different viewer", change: func(_ *Service, _ *fakeClock, req *core.ResolveRequest) error {
			req.User = &core.User{ID: 2}
			return nil
		}},
		{name: "different client", change: func(_ *Service, _ *fakeClock, req *core.ResolveRequest) error {
			req.Client.ClientID = "other"
			return nil
		}},
		{name: "expired", change: func(_ *Service, clock *fakeClock, _ *core.ResolveRequest) error {
			clock.add(time.Minute)
			return nil
		}},
		{name: "recently failed", change: func(s *Service, _ *fakeClock, _ *core.ResolveRequest) error {
			s.noteFailedHealth("source00")
			return nil
		}},
		{name: "blocked", change: func(s *Service, _ *fakeClock, _ *core.ResolveRequest) error {
			return s.MarkBad(context.Background(), "source00", "bad source")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clock := &fakeClock{t: time.Now()}
			idx := fetchFailIndexer{fakeIndexer: &fakeIndexer{releases: continuationReleases(1)}}
			cfg := testCfg()
			cfg.Resolver.OptimisticStart = false
			s := New(&idx, fakeHealth{}, nil, cfg, Options{Now: clock.now})
			defer s.Close()
			req := core.ResolveRequest{Title: matrixTitle(), User: &core.User{ID: 1}, Client: webCaps()}
			req.Client.ClientID = "screen"
			warm, _ := core.WithSpeculative(core.WithIndexerPurpose(t.Context(), core.IndexerPurposeWarmup))
			res, err := s.Resolve(warm, req)
			if err != nil || res == nil || !res.HealthVerified {
				t.Fatalf("warm-up = %+v, %v, want verified source", res, err)
			}
			idx.fail = map[string]error{"source00": core.ErrSourceUnavailable}
			if tc.change != nil {
				if err := tc.change(s, clock, &req); err != nil {
					t.Fatal(err)
				}
			}
			play := core.WithIndexerPurpose(t.Context(), core.IndexerPurposePlayback)
			res, err = s.Resolve(play, req)
			if tc.change == nil {
				if err != nil || res == nil || res.Release.ID != "source00" || !res.HealthVerified {
					t.Fatalf("play = %+v, %v, want verified warm source", res, err)
				}
				res, err = s.Resolve(play, req)
			}
			if res != nil || err == nil {
				t.Fatalf("play = %+v, %v, want only an eligible first Play to reuse the pick", res, err)
			}
		})
	}
}

func TestPlayCarriesWarmTimeoutPastValidationCap(t *testing.T) {
	releases := continuationReleases(maxHealthAttempts + 2)
	failures := make(map[string]error)
	for i := range releases {
		releases[i].Name = fmt.Sprintf("The.Signal.1999.1080p.WEB-DL.H264.AAC-G%02d", i)
		releases[i].Size += int64(i) * 100
		failures[releases[i].ID] = core.ErrArticleMissing
	}
	warmSource := releases[len(releases)-1]
	failures[warmSource.ID] = context.DeadlineExceeded
	idx := &fakeIndexer{releases: []core.Release{warmSource}}
	cfg := testCfg()
	cfg.Resolver.OptimisticStart = false
	cfg.Resolver.HealthRace = 1
	s := New(idx, timeoutHealth(failures), nil, cfg, Options{})
	defer s.Close()
	req := core.ResolveRequest{Title: matrixTitle(), User: &core.User{ID: 1}, Client: webCaps()}
	req.Client.ClientID = "screen"
	warm, _ := core.WithSpeculative(core.WithIndexerPurpose(t.Context(), core.IndexerPurposeWarmup))
	res, err := s.Resolve(warm, req)
	if err != nil || res == nil || res.HealthVerified || res.Release.ID != warmSource.ID {
		t.Fatalf("warm-up = %+v, %v, want timeout-only source", res, err)
	}

	// Discovery changed between the two requests. Keep the last-ranked
	// source in the result set beyond the foreground health budget.
	s.mu.Lock()
	clear(s.searchCache)
	s.mu.Unlock()
	idx.mu.Lock()
	idx.releases = releases
	idx.mu.Unlock()
	play := core.WithIndexerPurpose(t.Context(), core.IndexerPurposePlayback)
	res, err = s.Resolve(play, req)
	if err != nil || res == nil || res.HealthVerified || res.Release.ID != warmSource.ID {
		t.Fatalf("play = %+v, %v, want timeout-only warm source", res, err)
	}
	for _, c := range s.Traces()[0].Candidates {
		if c.ReleaseID == warmSource.ID && c.Attempted {
			t.Fatal("Play validated the warm source within the cap, so the carry was not exercised")
		}
	}
	if s.recentlyVerified(play, warmSource.ID) {
		t.Fatal("timeout-only warm source became verified")
	}
}
