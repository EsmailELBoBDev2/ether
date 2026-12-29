package newznab

import (
	"context"
	"errors"
	"testing"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

type refusingBackend struct{ searches int }

func (f *refusingBackend) Search(ctx context.Context, req core.SearchRequest, reserve func(context.Context, string) error) ([]core.Release, error) {
	if err := reserve(ctx, "hit"); err != nil {
		return nil, err
	}
	f.searches++
	return nil, &AccountRefusedError{Code: 401, Err: errors.New("sign-in failed")}
}

func (f *refusingBackend) FetchNZB(ctx context.Context, r core.Release, reserve func(context.Context, string) error) ([]byte, error) {
	return nil, errors.New("unused")
}

func (f *refusingBackend) ResolveTorrent(ctx context.Context, r core.Release, reserve func(context.Context, string) error) (core.Release, error) {
	return r, errors.New("unused")
}

type partlyRefusingBackend struct{ searches int }

func (f *partlyRefusingBackend) Search(ctx context.Context, req core.SearchRequest, reserve func(context.Context, string) error) ([]core.Release, error) {
	if err := reserve(ctx, "hit"); err != nil {
		return nil, err
	}
	f.searches++
	// Title A answered, title B got a bare 403 in the same search.
	return []core.Release{{GUID: "g1", Name: "Film.2020.1080p.WEB-DL", NZBURL: "https://site.invalid/nzb/1"}},
		&AccountRefusedError{Code: 403, Err: errors.New("forbidden")}
}

func (f *partlyRefusingBackend) FetchNZB(ctx context.Context, r core.Release, reserve func(context.Context, string) error) ([]byte, error) {
	return nil, errors.New("unused")
}

func (f *partlyRefusingBackend) ResolveTorrent(ctx context.Context, r core.Release, reserve func(context.Context, string) error) (core.Release, error) {
	return r, errors.New("unused")
}

// A 403 in a search that also got an answer does not rest the account:
// the same key was accepted a moment before. The next search asks
// again, both titles.
func TestPartlyRefusedSearchDoesNotRestBackend(t *testing.T) {
	ctx := context.Background()
	db, err := store.OpenMemory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	fb := &partlyRefusingBackend{}
	cfg := config.Indexer{ID: "site", Name: "Site", URL: "https://site.invalid", Kind: config.IndexerKindCardigann, Definition: "fake", Enabled: true}
	c := New(cfg, db, Options{Backend: func(config.Indexer) (Backend, error) { return fb, nil }})
	for i, title := range []string{"Film", "Other", "Third"} {
		_, _ = c.Search(ctx, core.SearchRequest{Type: core.TypeMovie, Title: title})
		if fb.searches != i+1 {
			t.Fatalf("search %d did not reach the backend: %d searches", i, fb.searches)
		}
	}
	if got := c.refusedHealth(ctx); got != "" {
		t.Fatalf("a partly refused search rested the account: health %q", got)
	}
}

// A backend site or add-on that refuses Ether's account rests at the
// same account layer as a Newznab indexer: one search reaches it, the
// rest of the pause answers without asking, and the rest survives a
// new Client over the same database (a restart).
func TestRefusingBackendRestsLikeAnIndexer(t *testing.T) {
	ctx := context.Background()
	db, err := store.OpenMemory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	fb := &refusingBackend{}
	cfg := config.Indexer{ID: "site", Name: "Site", URL: "https://site.invalid", Kind: config.IndexerKindCardigann, Definition: "fake", Enabled: true}
	opts := Options{Backend: func(config.Indexer) (Backend, error) { return fb, nil }}
	c := New(cfg, db, opts)
	for i := range 5 {
		if _, err := c.Search(ctx, core.SearchRequest{Type: core.TypeMovie, Title: "Film"}); err == nil {
			t.Fatalf("search %d: want an error", i)
		}
	}
	if fb.searches != 1 {
		t.Fatalf("refusing backend was searched %d times for 5 searches, want 1", fb.searches)
	}
	c = New(cfg, db, opts) // a restart
	if _, err := c.Search(ctx, core.SearchRequest{Type: core.TypeMovie, Title: "Film"}); err == nil {
		t.Fatal("search after restart: want an error")
	}
	if fb.searches != 1 {
		t.Fatalf("rest did not survive a restart: %d searches, want 1", fb.searches)
	}
	// Saving new credentials (the identity a backend key lives in)
	// ends the rest at once.
	cfg.Settings = map[string]string{"password": "new"}
	c.UpdateConfig(cfg)
	if _, err := c.Search(ctx, core.SearchRequest{Type: core.TypeMovie, Title: "Film"}); err == nil {
		t.Fatal("search with new credentials: want the backend's error from the wire")
	}
	if fb.searches != 2 {
		t.Fatalf("new credentials did not ask again at once: %d searches, want 2", fb.searches)
	}
}
