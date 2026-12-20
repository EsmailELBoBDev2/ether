package catalog

import (
	"context"
	"database/sql"
	"errors"
	"math/rand/v2"
	"slices"
	"sync"
	"time"

	"github.com/braedonsaunders/ether/internal/store"
)

const (
	summaryWriteRows = 64
	// backgroundSummaryRows is a background writer's summary chunk on
	// SQLite. Each chunk holds the database's only writer, and a viewer's
	// write (a Play saving its release's Parts) waits for the chunk in
	// progress (#1730). The rows are a fixed count, so a chunk's statements
	// keep one shape and stay prepared, and the cost of a row shows in the
	// sweep instead of being hidden by a chunk that shrinks to fit a time.
	backgroundSummaryRows = 16
	detailWriteRows       = 2
	seasonWriteRows       = 8
	tallyWriteRows        = 2000
	facetWriteRows        = 100
)

func (c *Catalog) runWriteChunk(ctx context.Context, write func(context.Context, *sql.Tx) error) error {
	return c.runWriteChunkWithOptions(ctx, nil, write)
}

func (c *Catalog) runWriteChunkWithOptions(ctx context.Context, opts *sql.TxOptions, write func(context.Context, *sql.Tx) error) error {
	return c.retryCatalogWrite(ctx, func(ctx context.Context) error {
		return c.tryWriteChunk(ctx, opts, write)
	})
}

// catalogWriteAttempts is how many times a catalogue write runs when
// PostgreSQL rolls it back for a deadlock or a serialization failure (or the
// alias lock scope moved under it), the first run included.
const catalogWriteAttempts = 8

// catalogRetryBackoff is the wait before the second run. It doubles before
// each further run, up to catalogRetryBackoffMax.
const (
	catalogRetryBackoff    = 50 * time.Millisecond
	catalogRetryBackoffMax = 2 * time.Second
)

// A deadlock or serialization failure aborts the transaction. Retry only
// those definite rollbacks since the outcome of a connection failure during
// commit may be unknown.
//
// Every run has the caller's context and nothing else: a retry is bounded by
// its number of runs, never by a clock. A clock (this used to be ten seconds
// for every retry of a chunk together) turned a write that had become slow,
// such as a title upsert whose trigger lost its index, into "context deadline
// exceeded" and hid why it was slow.
func (c *Catalog) retryCatalogWrite(ctx context.Context, write func(context.Context) error) error {
	if store.DialectOf(c.db) != store.Postgres {
		return write(ctx)
	}
	delay := catalogRetryBackoff
	var err error
	for run := 1; ; run++ {
		err = write(ctx)
		if !catalogTransactionAborted(err) || run == catalogWriteAttempts || ctx.Err() != nil {
			return err
		}
		if errors.Is(err, errAliasLockScopeChanged) {
			// The transaction saw new alias candidates. Running it again at
			// once takes their locks too; nothing is contended.
			continue
		}
		// Jitter keeps two writers that aborted each other from meeting
		// again on the same schedule.
		timer := time.NewTimer(delay/2 + rand.N(delay/2+1))
		select {
		case <-ctx.Done():
			timer.Stop()
			return err
		case <-timer.C:
		}
		delay = min(2*delay, catalogRetryBackoffMax)
	}
}

func catalogTransactionAborted(err error) bool {
	if errors.Is(err, errAliasLockScopeChanged) {
		return true
	}
	var pgErr interface{ SQLState() string }
	if !errors.As(err, &pgErr) {
		return false
	}
	switch pgErr.SQLState() {
	case "40001", "40P01":
		return true
	default:
		return false
	}
}

func (c *Catalog) tryWriteChunk(ctx context.Context, opts *sql.TxOptions, write func(context.Context, *sql.Tx) error) error {
	tx, err := store.WorkDB(ctx, c.db).BeginTx(ctx, opts)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := write(ctx, tx); err != nil {
		return err
	}
	return tx.Commit()
}

func (c *Catalog) writeSummaryChunks(ctx context.Context, count int, write func(start, end int) error) error {
	rows := summaryWriteRows
	if store.SQLiteBackgroundWriter(ctx) && store.DialectOf(c.db) == store.SQLite {
		rows = backgroundSummaryRows
	}
	for start := 0; start < count; start += rows {
		if count > 1 {
			if err := store.WaitWALBudget(ctx, c.db); err != nil {
				return err
			}
		}
		if err := write(start, min(start+rows, count)); err != nil {
			return err
		}
	}
	return nil
}
