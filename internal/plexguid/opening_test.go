package plexguid

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

func openingUpstream(t *testing.T, hold <-chan struct{}, matches, record *atomic.Int32) *httptest.Server {
	const guid = "plex://movie/5d7768265af944001f1f6976"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hold != nil {
			<-hold
		}
		if strings.HasSuffix(r.URL.Path, "/matches") {
			matches.Add(1)
		} else {
			record.Add(1)
		}
		fmt.Fprintf(w, `{"MediaContainer":{"Metadata":[{"guid":%q,"type":"movie","title":"Fight Club","year":1999,"Guid":[{"id":"tmdb://550"}]}]}}`, guid)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// Everybody who needs a title's identity waits for the same lookup, and its
// record is handed on once.
func TestOneLookupForEverybody(t *testing.T) {
	db := store.OpenTest(t)
	k := core.MovieKey(550)
	seedCatalogTitle(t, db, k, "movie", "Fight Club", 1999)
	var matches, record, kept atomic.Int32
	hold := make(chan struct{})
	upstream := openingUpstream(t, hold, &matches, &record)
	s := New(db, Options{BaseURL: upstream.URL, Token: func() string { return "fixture" }, Background: true,
		Record: func(context.Context, core.RatingKey, string, json.RawMessage) { kept.Add(1) }})
	defer s.Close()

	opened := s.BeginOpen(t.Context(), k)
	s.Schedule(k)
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			if guid, err := s.Resolve(t.Context(), k); err != nil || guid == "" {
				t.Errorf("Resolve = %q, %v", guid, err)
			}
		})
	}
	close(hold)
	wg.Wait()
	<-opened
	s.Wait()
	if matches.Load() != 1 || record.Load() != 1 || kept.Load() != 1 {
		t.Errorf("matches %d, records %d, handed on %d, want 1 each", matches.Load(), record.Load(), kept.Load())
	}
	if _, ok := s.CachedCredits(t.Context(), k, s.Cached(t.Context(), k)); !ok {
		t.Error("the credits of the record weren't stored")
	}
	if s.BeginOpen(t.Context(), k) != nil {
		t.Error("there was something left to wait for")
	}
}

// A title whose details aren't stored yet has no year to prove a match by.
// That isn't kept as Plex's answer.
func TestLookupBeforeTheDetailsIsNoAnswer(t *testing.T) {
	db := store.OpenTest(t)
	k := core.MovieKey(550)
	seedCatalogTitle(t, db, k, "movie", "Fight Club", 0)
	if _, err := db.Exec(`UPDATE catalog_titles SET detail_at=0 WHERE key=?`, int64(k)); err != nil {
		t.Fatal(err)
	}
	var matches, record atomic.Int32
	upstream := openingUpstream(t, nil, &matches, &record)
	ensured := core.ErrDetailPending
	s := New(db, Options{BaseURL: upstream.URL, Token: func() string { return "fixture" },
		EnsureTitle: func(context.Context, core.RatingKey) error { return ensured }})
	defer s.Close()
	if guid, err := s.Resolve(t.Context(), k); err == nil || guid != "" {
		t.Fatalf("Resolve = %q, %v before the details", guid, err)
	}
	ensured = nil
	if _, err := s.Resolve(t.Context(), k); !errors.Is(err, errUndated) {
		t.Fatalf("Resolve without a year = %v", err)
	}
	if _, err := db.Exec(`UPDATE catalog_titles SET year=1999,detail_at=1000 WHERE key=?`, int64(k)); err != nil {
		t.Fatal(err)
	}
	if guid, err := s.Resolve(t.Context(), k); err != nil || guid == "" {
		t.Fatalf("Resolve = %q, %v once the details are stored", guid, err)
	}
}
