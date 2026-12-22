package store

import (
	"context"
	"database/sql"
	"sync"
)

// A long read (the integrity check, a backup's VACUUM INTO) holds one SQLite
// read snapshot for its whole run. While it does, the checkpointer cannot
// copy frames past it and the WAL cannot restart, so a bulk writer running
// beside it grows the WAL without bound and every read searches a larger
// WAL index. Long reads therefore announce themselves: the end of one is an
// event for the WAL's reclaimer (wal_hold.go), so bulk writers held for the
// WAL (WaitWALBudget) start again as soon as it has been truncated.
// Interactive writes never wait here.
// BeginLongRead marks a read that holds one snapshot of the whole database,
// so the WAL reclaimer can distinguish maintenance from an unexpected hold.
// The returned func ends it and wakes the reclaimer.
func BeginLongRead(db *sql.DB, _ string) func() {
	pool := sqlitePoolOf(db)
	if pool == nil || pool.gate == nil {
		return func() {}
	}
	gate := pool.gate
	gate.walLongReads.Add(1)
	return sync.OnceFunc(func() {
		gate.walLongReads.Add(-1)
		gate.kickReclaim()
	})
}

// WaitWALBudget is the bulk writers' back-pressure between batches. It
// returns at once within budget or in maintenance. Under the pre-migrate
// snapshot fence only background bulk writers wait for the copy to end.
// Once checkpoints are allowed again the WAL holds
// chunk turns, as the end of a chunk's turn over the budget does
// (wal_hold.go), and the writer waits for that hold to end. The gate's
// reclaimer copies and truncates the WAL after each event that could let it
// (a writer's turn ending, a connection coming back, an announced long read
// ending, the runtime checkpointer's pass), so nothing here polls, and
// nothing gives up after a fixed time: a reader that keeps the WAL for long
// is reported as what it is (SetWALHoldReporter) while the writer keeps
// waiting. Cancelling ctx returns its error. PostgreSQL returns at once.
func WaitWALBudget(ctx context.Context, db *sql.DB) error {
	if db == nil || DialectOf(db) == Postgres {
		return nil
	}
	gate := gateOfDB(ctx, db)
	if SQLiteBackgroundWriter(ctx) && QueryStatsFrom(ctx) == nil {
		if err := gate.waitSnapshotWAL(ctx); err != nil {
			return err
		}
	}
	if gate.holdForBulkWrite() {
		if err := gate.awaitWAL(ctx); err != nil {
			return ctx.Err()
		}
	}
	return nil
}
