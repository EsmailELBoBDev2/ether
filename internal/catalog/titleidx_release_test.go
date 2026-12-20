package catalog

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"testing"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/store"
)

// A title index swap that finds another index build holding the session
// runs when that build releases it, not at its next hourly turn: the
// reporter's swap was "deferred due to a database lock" after every sync.
func TestTitleIndexSwapRunsWhenTheSessionIsReleased(t *testing.T) {
	t.Run("release after deferral", func(t *testing.T) { testTitleIndexSwapRelease(t, false) })
	t.Run("release before waiter registration", func(t *testing.T) { testTitleIndexSwapRelease(t, true) })
}

func testTitleIndexSwapRelease(t *testing.T, early bool) {
	t.Helper()
	ctx := t.Context()
	db, err := store.OpenMemoryOwnDatabase(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if store.DialectOf(db) != store.Postgres {
		t.Skip("SQLite builds indexes in its one writer")
	}
	c, err := New(db, nil, config.Catalog{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	if err := c.upsertMany(ctx, counterMovies(1, 4, "Swap"), upsertOpts{browsable: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.RebuildRank(ctx); err != nil {
		t.Fatal(err)
	}
	swapRan := make(chan (<-chan struct{}), 1)
	releaseHeard := make(chan struct{}, 1)
	store.OnIndexBuildReleased(db, func(bool) {
		if ran := c.IndexBuildReleased(); ran != nil {
			swapRan <- ran
		}
		select {
		case releaseHeard <- struct{}{}:
		default:
		}
	})
	t.Cleanup(func() { store.OnIndexBuildReleased(db, nil) })

	// Another build holds the session until told to finish.
	holding, finish := make(chan struct{}), make(chan struct{})
	releaseHolder := sync.OnceFunc(func() { close(finish) })
	defer releaseHolder()
	held := make(chan error, 1)
	go func() {
		_, err := store.TryPostgresIndexBuild(ctx, db, func(*sql.Conn) error {
			close(holding)
			<-finish
			return nil
		})
		held <- err
	}()
	select {
	case <-holding:
	case err := <-held:
		t.Fatalf("competing build did not acquire the session: %v", err)
	}
	releases := c.titleIndexReleases.Load()
	if early {
		// Stop after a failed acquisition, before the swap records its wait.
		ready, busy, err := store.TryPostgresIndexBuildOrWait(ctx, db, func(*sql.Conn) error { return nil })
		if ready || !busy || err != nil {
			t.Fatalf("index-build session ready=%v busy=%v err=%v", ready, busy, err)
		}
	} else {
		if err := c.swapTitleIndexes(ctx); !errors.Is(err, errTitleIndexSwapDeferred) {
			t.Fatalf("swap beside another build: %v, want deferred", err)
		}
		if !c.titleIndexSwapWaits.Load() || c.titleIndexOldsGone.Load() {
			t.Fatal("deferred swap is not waiting for the release")
		}
	}
	releaseHolder()
	if err := <-held; err != nil {
		t.Fatal(err)
	}
	if early {
		<-releaseHeard
		ran := c.waitForTitleIndexRelease(releases)
		if ran == nil {
			t.Fatal("swap missed the release that arrived before it was waiting")
		}
		<-ran
	} else {
		<-<-swapRan
	}
	if !c.titleIndexOldsGone.Load() {
		t.Fatal("the swap the release ran did not finish")
	}
	left, err := c.titleIndexOldsLeft(context.Background())
	if err != nil || left {
		t.Fatalf("old indexes left %v, err %v", left, err)
	}
}
