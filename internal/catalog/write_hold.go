package catalog

import (
	"context"
	"database/sql"
	"errors"

	"github.com/braedonsaunders/ether/internal/store"
)

const (
	summaryWriteRows = 64
	detailWriteRows  = 2
	seasonWriteRows  = 8
	tallyWriteRows   = 2000
	facetWriteRows   = 100
)

func (c *Catalog) runWriteChunk(ctx context.Context, write func(context.Context, *sql.Tx) error) error {
	return c.runWriteChunkWithOptions(ctx, nil, write)
}

func (c *Catalog) runWriteChunkWithOptions(ctx context.Context, opts *sql.TxOptions, write func(context.Context, *sql.Tx) error) error {
	return c.retryCatalogWrite(ctx, func(ctx context.Context) error {
		return c.tryWriteChunk(ctx, opts, write)
	})
}

// catalogWriteAttempts bounds how often one write is retried after its
// transaction was aborted. Each abort means another writer got there first
// and has since finished or holds the rows the retry will wait on.
const catalogWriteAttempts = 8

// A deadlock, a serialization failure or a raced insert aborts the
// transaction. Retry only those definite rollbacks since the outcome of a
// connection failure during commit may be unknown.
//
// A retry starts at once, with no timer and no deadline of its own (#1729):
// the abort came after this write waited for the other writer, so the
// other writer has committed (a raced insert, a 40001) or still holds
// locks the retry then waits on (a deadlock victim). Waiting on that lock
// is the backoff, and it ends when the other writer does. A fixed budget
// cancelled healthy writes that were queued behind a long one. The
// caller's context still bounds the whole write.
func (c *Catalog) retryCatalogWrite(ctx context.Context, write func(context.Context) error) error {
	if store.DialectOf(c.db) != store.Postgres {
		return write(ctx)
	}
	var err error
	for attempt := 1; ; attempt++ {
		err = write(ctx)
		if errors.Is(err, errAliasLockScopeChanged) && ctx.Err() == nil {
			// A wider lock set, not a conflict: it does not use an attempt.
			attempt--
			continue
		}
		if !catalogTransactionAborted(err) || ctx.Err() != nil || attempt == catalogWriteAttempts {
			return err
		}
		c.abortedWrites.Add(1)
		c.log.Debug("catalog: write aborted, retrying", "attempt", attempt, "err", err)
	}
}

func catalogTransactionAborted(err error) bool {
	if errors.Is(err, errAliasLockScopeChanged) || errors.Is(err, errTitleInsertRaced) {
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
	for start := 0; start < count; start += summaryWriteRows {
		if count > 1 {
			if err := store.WaitWALBudget(ctx, c.db); err != nil {
				return err
			}
		}
		if err := write(start, min(start+summaryWriteRows, count)); err != nil {
			return err
		}
	}
	return nil
}
