package resolver

import (
	"context"
	"testing"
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
	db := openTestDB(t)
	s := New(nil, nil, db, testCfg(), Options{})
	t.Cleanup(func() { _ = s.Close() })
	key := core.MovieKey(603)
	known := []core.Release{{ID: "release-a"}, {ID: "release-b"}}
	if !s.publishSearchParts(key, known) {
		t.Fatal("first publish failed")
	}
	ctx := context.Background()
	hold, err := db.BeginTx(store.WithBackgroundDB(ctx), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hold.ExecContext(ctx, `INSERT INTO plex_release_parts(rating_key,release_id) VALUES(?,?)`, key, "background"); err != nil {
		t.Fatal(err)
	}
	// Known releases: published while the background writer holds.
	if !s.publishSearchParts(key, append(known, known[0])) {
		t.Fatal("republishing known releases failed behind a background writer")
	}
	// A new release queues behind the holder and is published when it ends.
	done := make(chan bool, 1)
	go func() { done <- s.publishSearchParts(key, append(known, core.Release{ID: "release-c"})) }()
	time.AfterFunc(1500*time.Millisecond, func() { _ = hold.Commit() })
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
}
