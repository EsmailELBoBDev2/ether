package catalog

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/store"
)

// A title index swap that finds another index build holding the session
// runs when that build releases it, not at its next hourly turn: the
// reporter's swap was "deferred due to a database lock" after every sync.
func TestTitleIndexSwapRunsWhenTheSessionIsReleased(t *testing.T) {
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
	if err := c.upsertMany(ctx, counterMovies(1, 4, "Swap"), upsertOpts{browsable: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.RebuildRank(ctx); err != nil {
		t.Fatal(err)
	}
	swapRan := make(chan (<-chan struct{}), 1)
	store.OnIndexBuildReleased(db, func(bool) {
		if ran := c.IndexBuildReleased(); ran != nil {
			swapRan <- ran
		}
	})
	t.Cleanup(func() { store.OnIndexBuildReleased(db, nil) })

	// Another build holds the session until told to finish.
	holding, finish := make(chan struct{}), make(chan struct{})
	held := make(chan error, 1)
	go func() {
		_, err := store.TryPostgresIndexBuild(ctx, db, func(*sql.Conn) error {
			close(holding)
			<-finish
			return nil
		})
		held <- err
	}()
	<-holding
	if err := c.swapTitleIndexes(ctx); !errors.Is(err, errTitleIndexSwapDeferred) {
		t.Fatalf("swap beside another build: %v, want deferred", err)
	}
	if !c.titleIndexSwapWaits.Load() || c.titleIndexOldsGone.Load() {
		t.Fatal("deferred swap is not waiting for the release")
	}
	close(finish)
	if err := <-held; err != nil {
		t.Fatal(err)
	}
	// The release starts the waiting swap.
	<-<-swapRan
	if !c.titleIndexOldsGone.Load() {
		t.Fatal("the swap the release ran did not finish")
	}
	left, err := c.titleIndexOldsLeft(context.Background())
	if err != nil || left {
		t.Fatalf("old indexes left %v, err %v", left, err)
	}
}
