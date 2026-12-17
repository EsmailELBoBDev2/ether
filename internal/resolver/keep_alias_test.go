package resolver

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

// Stored aliases are shared with Play. Neither ranking entry point
// rechecks an unexpired alias, even after the metadata source changes.
func TestKeepAliasAfterRestart(t *testing.T) {
	for _, mode := range []string{"control-no-alias", "unavailable", "corrected"} {
		t.Run(mode, func(t *testing.T) {
			db := store.OpenTest(t)
			clock := &fakeClock{t: time.Unix(1_800_000_000, 0)}
			cfg := testCfg()
			title := metadataEpisode()
			req := searchRequestFor(title)
			alias := withParsed(rel("alias", "Los Simpsons - Temporada 7 [HDTV][Cap.703][Castellano]", 1500))

			if mode != "control-no-alias" {
				s1 := New(&fakeIndexer{}, fakeHealth{}, db, cfg, Options{Now: clock.now,
					ReleaseTitleIDs: func(context.Context, core.MediaType, string) (core.IDs, error) {
						return core.IDs{TMDB: 456, IMDB: "tt0096697", TVDB: 71663}, nil
					}})
				s1.prepareReleaseTitles(core.WithExplicitPlay(t.Context()), title, req, []core.Release{alias})
				if !s1.metadataTitleMatches(alias, req) {
					t.Fatal("setup: Play alias not stored")
				}
				s1.Close()
			}
			clock.add(time.Hour)

			var calls atomic.Int32
			s2 := New(&fakeIndexer{}, fakeHealth{}, db, cfg, Options{Now: clock.now,
				SeriesNamesake: func(context.Context, core.RatingKey, string, int) (bool, error) { return false, nil },
				ReleaseTitleIDs: func(context.Context, core.MediaType, string) (core.IDs, error) {
					calls.Add(1)
					if mode == "corrected" {
						return core.IDs{TMDB: 999}, nil
					}
					return core.IDs{}, errors.New("source unavailable")
				}})
			defer s2.Close()
			ctx, cov := core.WithSearchCoverage(core.WithIndexerPurpose(core.WithKeptBackground(t.Context()), core.IndexerPurposeKeep))
			_, reason, err := s2.FeedCandidate(ctx, title, alias)
			idx := s2.SearchEvidenceCandidate(ctx, title, []core.Release{alias})
			want := mode != "control-no-alias"
			if err != nil || (reason == "") != want || (idx == 0) != want || cov.MissingEvidence() || calls.Load() != 0 {
				t.Fatalf("reason %q, index %d, err %v, gap %t, calls %d", reason, idx, err, cov.MissingEvidence(), calls.Load())
			}
		})
	}
}
