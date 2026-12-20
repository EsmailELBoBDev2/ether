package store

import (
	"context"
	"database/sql"
	"sync/atomic"
	"testing"
	"time"
)

// TestOpenWaitsForTheCurrentBuildOnly runs a chain of back-to-back holders
// of the index-build session, as a repair pass over several missing indexes
// or RunDeferredPostgresIndexes over several migrations does, each holding
// it for hold with only the reconnect between them, while a node opens the
// database. The open asks for the migration lock without waiting in the
// database, so it has no place in line; its "opener waiting" marker makes
// every builder that takes the session after it arrived hand it back. The
// open so waits for the holder of the moment, never for the whole chain.
//
// The verdict counts the holds that began before the open was done, not
// time; the wait is logged.
func TestOpenWaitsForTheCurrentBuildOnly(t *testing.T) {
	const hold, chain = 400 * time.Millisecond, 15
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	db, err := OpenMemoryOwnDatabase(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if DialectOf(db) != Postgres {
		t.Skip("PostgreSQL only: SQLite has no index-build session")
	}
	first := make(chan struct{})
	done := make(chan struct{})
	var holds atomic.Int32
	go func() {
		defer close(done)
		for i := 0; i < chain && ctx.Err() == nil; i++ {
			_, _ = tryPostgresIndexBuild(ctx, db, func(*sql.Conn) error {
				if holds.Add(1) == 1 {
					close(first)
				}
				time.Sleep(hold)
				return nil
			})
		}
	}()
	select {
	case <-first:
	case <-done:
		t.Fatal("the chain never took the session")
	}
	start := time.Now()
	if err := Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	waited := time.Since(start)
	before := holds.Load()
	<-done
	t.Logf("the open waited %v; the chain held the session %d times before it was done (%d in all, of %d, each %v)",
		waited.Round(time.Millisecond), before, holds.Load(), chain, hold)
	// The holder of the moment, and at most one that took the session in
	// the instant before the open's marker was in place.
	if before > 2 {
		t.Fatalf("the open waited for %d holds of the session, not only the one that held it when it arrived", before)
	}
}
