package resolver

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/animemap"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

// Play stores an answer Keep's own decoder would reject; Keep must recheck it.
func TestKeepRechecksPlayPayload(t *testing.T) {
	for _, body := range []string{
		`{"items":[{"alID":1}]}`,
		`{"totalPages":2,"items":[{"alID":1,"expand":{"trs":[]}}]}`,
	} {
		t.Run(body, func(t *testing.T) {
			clock := &fakeClock{t: time.Unix(1800000000, 0)}
			reply := body
			client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(reply))}, nil
			})}
			m := testAnimeMap(t, nil)
			s := New(&fakeIndexer{}, fakeHealth{}, store.OpenTest(t), testCfg(), Options{Now: clock.now, AnimeIDs: m, SeaDexClient: client})
			defer s.Close()
			req := searchRequestFor(testAnimeEpisode())
			if id, _, ok, err := m.Lookup(core.WithKeptBackground(t.Context()), req, animemap.AniList); err != nil || !ok || id != 1 {
				t.Fatal("map", id, ok, err)
			}
			// Control: Keep's own fetch of this body is a gap.
			if _, err := s.fetchSeaDex(core.WithKeptBackground(t.Context()), 1); err == nil {
				t.Fatal("Keep accepted body itself")
			}
			s.runSeaDexJob(false, seaDexJob{alID: 1}) // Play
			ctx, cov := core.WithSearchCoverage(core.WithKeptBackground(t.Context()))
			entry := s.seaDexForRank(ctx, req, false)
			if err := s.flushSeaDex(ctx); err != nil {
				t.Fatal(err)
			}
			if entry != nil || !cov.MissingEvidence() {
				t.Fatal("Keep trusted an unconfirmed payload", entry, cov.MissingEvidence())
			}
			clock.add(time.Hour)
			reply = `{"items":[{"alID":1,"expand":{"trs":[]}}]}`
			ctx, cov = core.WithSearchCoverage(core.WithKeptBackground(t.Context()))
			if got := s.seaDexForRank(ctx, req, false); got != nil || !cov.MissingEvidence() {
				t.Fatal("expected recheck")
			}
			if err := s.flushSeaDex(ctx); err != nil {
				t.Fatal(err)
			}
			ctx, cov = core.WithSearchCoverage(core.WithKeptBackground(t.Context()))
			if got := s.seaDexForRank(ctx, req, false); got == nil || !got.empty() || cov.MissingEvidence() {
				t.Fatal("no confirmed result")
			}
		})
	}
}

func TestKeepMappingOrder(t *testing.T) {
	m := testAnimeMap(t, nil)
	s := New(&fakeIndexer{}, fakeHealth{}, nil, testCfg(), Options{AnimeIDs: m})
	defer s.Close()
	aired := searchRequestFor(testAnimeEpisode())
	dvd := aired
	dvd.EpisodeOrder = core.EpisodeOrder{Source: core.MetadataTVDB, Kind: "dvd"}
	ctx := core.WithKeptBackground(t.Context())
	s.runSeaDexJob(true, seaDexJob{reqKey: seaDexLookupKey(dvd), sreq: dvd})
	if _, known := s.cachedSeaDexAniListID(ctx, seaDexLookupKey(aired), aired, s.now()); known {
		t.Error("DVD lookup without a map answered the aired question")
	}
}

func TestKeepNamesAfterRestart(t *testing.T) {
	m := testAnimeMap(t, nil)
	s := New(&fakeIndexer{}, fakeHealth{}, nil, testCfg(), Options{AnimeIDs: m, SeaDexClient: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"items":[]}`))}, nil
	})}})
	defer s.Close()
	title := testAnimeEpisode()
	req := searchRequestFor(title)
	s.runSeaDexJob(false, seaDexJob{alID: 1, reqKey: seaDexLookupKey(req)})
	for _, cold := range []bool{true, false} {
		ctx, cov := core.WithSearchCoverage(core.WithKeptBackground(t.Context()))
		if result := s.SearchEvidenceCandidate(ctx, title, nil); result != -1 {
			t.Fatal(result)
		}
		if err := s.flushSeaDex(ctx); err != nil {
			t.Fatal(err)
		}
		_, gen := m.EntriesMemory(req)
		if cov.MissingEvidence() != cold || gen == 0 {
			t.Fatalf("cold %v gap %v generation %d", cold, cov.MissingEvidence(), gen)
		}
	}
}

func TestKeepExplicitEmptyRelation(t *testing.T) {
	s := New(&fakeIndexer{}, fakeHealth{}, nil, testCfg(), Options{SeaDexClient: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"items":[{"alID":1,"trs":[]}]}`))}, nil
	})}})
	defer s.Close()
	if _, err := s.fetchSeaDex(core.WithKeptBackground(t.Context()), 1); err != nil {
		t.Fatal(err)
	}
}

func TestKeepSiblingPayload(t *testing.T) {
	client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"items":[{"alID":2,"expand":{"trs":[{"infoHash":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}]}}]}`))}, nil
	})}
	s := New(&fakeIndexer{}, fakeHealth{}, nil, testCfg(), Options{SeaDexClient: client})
	defer s.Close()
	s.runSeaDexJob(false, seaDexJob{alID: 2})
	for _, gap := range []bool{true, false} {
		ctx, cov := core.WithSearchCoverage(core.WithKeptBackground(t.Context()))
		check := s.animeHashMatcher([]animemap.Entry{{IDs: map[string]int64{animemap.AniList: 2}}}, nil)
		target, foreign := check(ctx, strings.Repeat("a", 40))
		if err := s.flushSeaDex(ctx); err != nil {
			t.Fatal(err)
		}
		if cov.MissingEvidence() != gap || target || foreign == gap {
			t.Fatalf("gap=%t target=%t foreign=%t", cov.MissingEvidence(), target, foreign)
		}
	}
}
