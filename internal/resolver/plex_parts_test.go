package resolver

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/partids"
	"github.com/braedonsaunders/ether/internal/store"
)

// #1730: a search answer's Parts are published before its releases reach
// pre-play metadata. Releases that already have their Parts need no writer,
// so a background writer holding SQLite's only writer cannot make the answer
// fail and be dropped; a new release waits for its turn instead of failing
// after a second.
func TestPublishSearchPartsBesideABackgroundWriter(t *testing.T) {
	// The clock is the bubble's: the background writer holds for longer
	// than the former one-second deadline without the test waiting.
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		db, err := store.OpenPath(ctx, filepath.Join(t.TempDir(), "ether.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		s := New(nil, nil, db, testCfg(), Options{})
		defer s.Close()
		key := core.MovieKey(603)
		known := []core.Release{{ID: "release-a"}, {ID: "release-b"}}
		if !s.publishSearchParts(ctx, key, known) {
			t.Fatal("first publish failed")
		}
		hold, err := db.BeginTx(store.WithBackgroundDB(ctx), nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := hold.ExecContext(ctx, `INSERT INTO plex_release_parts(rating_key,release_id) VALUES(?,?)`, key, "background"); err != nil {
			t.Fatal(err)
		}
		// Known releases: published while the background writer holds.
		if !s.publishSearchParts(ctx, key, append(known, known[0])) {
			t.Fatal("republishing known releases failed behind a background writer")
		}
		// A new release queues behind the holder and is published when it
		// ends.
		done := make(chan bool, 1)
		go func() { done <- s.publishSearchParts(ctx, key, append(known, core.Release{ID: "release-c"})) }()
		synctest.Wait()
		select {
		case <-done:
			t.Fatal("a new release was published while the background writer held")
		default:
		}
		time.Sleep(3 * time.Second)
		if err := hold.Commit(); err != nil {
			t.Fatal(err)
		}
		if !<-done {
			t.Fatal("a new release's publish failed behind a background writer")
		}
		missing, err := partids.Unpublished(ctx, db, key, []string{"release-a", "release-c", "release-c", "background", "release-d"})
		if err != nil {
			t.Fatal(err)
		}
		if len(missing) != 1 || missing[0] != "release-d" {
			t.Fatalf("unpublished = %v, want [release-d]", missing)
		}
	})
}

func TestPlexAutoTapHandsOffWhileSearchPartsWaitForWriter(t *testing.T) {
	var db *sql.DB
	if os.Getenv(store.TestPostgresEnv) != "" {
		db = store.OpenTest(t)
	} else {
		// A disk-backed WAL fixture lets the lookup read beside a writer.
		db = openTestDB(t)
	}
	row := rel("cold-source", "Severance.S01E01.1080p.WEB-DL.DD5.1.H264-GROUP", 3000)
	idx := &gatedStreamIndexer{
		batch1: []core.Release{row}, batch1Sent: make(chan struct{}), releaseSlow: closedDone,
	}
	cfg := testCfg()
	cfg.Resolver.OptimisticStart = true
	s := New(idx, fakeHealth{}, db, cfg, Options{})
	t.Cleanup(func() { _ = s.Close() })
	title := &core.Title{
		Key: core.EpisodeKey(95396, 1, 1), Type: core.TypeEpisode,
		Title: "Good News About Hell", ShowTitle: "Severance", ShowYear: 2022,
		ShowIDs: core.IDs{TMDB: 95396}, Season: 1, Episode: 1, Runtime: 60 * time.Minute,
	}
	search := searchRequestFor(title)
	guard, stop := context.WithTimeout(t.Context(), 15*time.Second)
	defer stop()
	hold, err := db.BeginTx(store.WithBackgroundDB(guard), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Rollback()
	// SQLite holds the writer gate. PostgreSQL waits for this exact key's
	// uncommitted unique entry. Roll back so the search must publish it.
	if err := partids.Publish(guard, hold, title.Key, []string{row.ID}); err != nil {
		t.Fatal(err)
	}
	caps := webCaps()
	caps.Protocol = "plex"
	caps.Product, caps.Platform = "Plex for Android (TV)", "Android"
	caps.DeviceName, caps.Version = "Sony BRAVIA", "2026.24.1"
	tap := core.WithPlexTapPreparation(core.WithExplicitPlay(guard))
	ctx, cancel := context.WithTimeout(tap, 8*time.Second)
	defer cancel()
	prep := newSearchPreparation(ctx, s, core.ResolveRequest{Title: title, Client: caps}, search, SelectProfile(cfg.Quality, caps, nil), "", false)
	defer prep.close()
	rows, _, err := s.searchCached(context.WithValue(ctx, searchPreparationKey{}, prep), search, false)
	if err != nil || len(rows) != 1 || rows[0].ID != row.ID || !prep.partial.Load() {
		t.Fatalf("Auto handoff while the writer is held: rows=%v err=%v", rows, err)
	}
	cancel()
	if rows := s.peekLiveSearch(searchCacheKey(search)); len(rows) != 0 {
		t.Fatalf("live offers included uncommitted Parts: %v", rows)
	}
	if _, ok := s.searchEntryFor(search); ok {
		t.Fatal("cache exposed the result while its Part was still uncommitted")
	}
	_, _, done, changed := prep.live.snapshot()
	if done {
		t.Fatal("the live search finished before its Parts were published")
	}
	if err := hold.Rollback(); err != nil {
		t.Fatal(err)
	}
	for !done {
		select {
		case <-changed:
		case <-guard.Done():
			t.Fatalf("waiting for Parts and final search publication: %v", guard.Err())
		}
		_, _, done, changed = prep.live.snapshot()
	}
	entry, ok := s.searchEntryFor(search)
	if !ok || len(entry.results) != 1 || entry.results[0].ID != row.ID {
		t.Fatalf("published search cache = %+v, present=%v", entry, ok)
	}
	var id int64
	if err := db.QueryRowContext(guard, `SELECT id FROM plex_release_parts WHERE rating_key=? AND release_id=?`, title.Key, row.ID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	part := partids.EncodeRelease(id, true)
	if key, release, ok := partids.LookupRelease(guard, db, part); !ok || key != title.Key || release != partids.ReleaseChoicePrefix+row.ID {
		t.Fatalf("Part %d resolved to key=%v release=%q present=%v", part, key, release, ok)
	}
}
