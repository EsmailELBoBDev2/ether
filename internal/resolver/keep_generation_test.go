package resolver

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/animemap"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

// changingMap is the real animemap with one hook: after the Keep job's Lookup has
// returned (inside the window before saveSeaDexKey reads the generation) it
// runs what concurrent goroutines could do: a Play refresh that publishes a
// new snapshot, then another Keep lookup that marks it checked.
type changingMap struct {
	*animemap.Service
	inject atomic.Pointer[func()]
}

func (m *changingMap) Lookup(ctx context.Context, req core.SearchRequest, db string) (int64, int, bool, error) {
	id, ep, ok, err := m.Service.Lookup(ctx, req, db)
	if core.KeepWork(ctx) {
		if f := m.inject.Swap(nil); f != nil {
			(*f)()
		}
	}
	return id, ep, ok, err
}

func TestKeepMappingGeneration(t *testing.T) {
	const v1 = `[{"type":"TV","anilist_id":1,"anidb_id":23,"themoviedb_id":{"tv":30991},"season":{"tmdb":1}},{"type":"MOVIE","anilist_id":5,"themoviedb_id":{"movie":[112233]}}]`
	// v2: the source removed (corrected) the 30991 -> AniList 1 mapping.
	const v2 = `[{"type":"MOVIE","anilist_id":5,"themoviedb_id":{"movie":[112233]}}]`
	var body atomic.Value
	body.Store(v1)
	clock := &fakeClock{t: time.Unix(1800000000, 0)}
	mapClient := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body.Load().(string)))}, nil
	})}
	m := &changingMap{Service: animemap.New(animemap.Options{URL: "https://map.invalid/f", Client: mapClient, Now: clock.now, TTL: 24 * time.Hour})}
	sdClient := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"totalPages":1,"items":[{"alID":1,"trs":[]}]}`))}, nil
	})}
	db := store.OpenTest(t)
	s := New(&fakeIndexer{}, fakeHealth{}, db, testCfg(), Options{Now: clock.now, AnimeIDs: m, SeaDexClient: sdClient})
	t.Cleanup(func() { s.Close() })
	req := searchRequestFor(testAnimeEpisode())
	movie := core.SearchRequest{Type: core.TypeMovie, IDs: core.IDs{TMDB: 112233}}
	play := core.WithExplicitPlay(t.Context())

	// Gen 1 published by Play only (not Keep-checked), so Keep's job must look up.
	if _, _, ok, err := m.Lookup(play, req, animemap.AniList); !ok || err != nil {
		t.Fatal("setup", ok, err)
	}
	clock.add(24*time.Hour - time.Second)

	inject := func() {
		body.Store(v2)
		clock.add(2 * time.Second) // Play's feed is due; its refresh lands now.
		if _, _, _, err := m.Service.Lookup(play, movie, animemap.AniList); err != nil {
			t.Error("play refresh", err)
		}
		other, _ := core.WithSearchCoverage(core.WithKeptBackground(t.Context()))
		if _, _, ok, err := m.Service.Lookup(other, movie, animemap.AniList); !ok || err != nil {
			t.Error("second keep lookup", ok, err)
		}
	}
	m.inject.Store(&inject)
	s.runSeaDexJob(true, seaDexJob{reqKey: seaDexLookupKey(req), sreq: req})

	// Play sees the refreshed map miss in memory and after restart.
	for _, restart := range []bool{false, true} {
		reader := s
		if restart {
			reader = New(&fakeIndexer{}, fakeHealth{}, db, testCfg(), Options{Now: clock.now, AnimeIDs: m, SeaDexClient: sdClient})
			defer reader.Close()
		}
		if id, known := reader.cachedSeaDexAniListID(play, seaDexLookupKey(req), req, clock.now()); known || id != 0 {
			t.Errorf("restart=%v: Play got obsolete ID %d, known %v", restart, id, known)
		}
	}
	keep, cov := core.WithSearchCoverage(core.WithKeptBackground(t.Context()))
	_, _, curOK, curErr := m.Service.Lookup(keep, req, animemap.AniList)
	id, known := s.cachedSeaDexAniListID(keep, seaDexLookupKey(req), req, clock.now())
	if curOK || curErr != nil || cov.Incomplete() || m.KeepGeneration() == 0 || known && id != 0 {
		t.Fatalf("current lookup %v, %v, cached id %d known %v", curOK, curErr, id, known)
	}
	s.runSeaDexJob(true, seaDexJob{reqKey: seaDexLookupKey(req), sreq: req})
	if id, known := s.cachedSeaDexAniListID(keep, seaDexLookupKey(req), req, clock.now()); !known || id != 0 {
		t.Fatal("current miss was not confirmed", id, known)
	}
}
