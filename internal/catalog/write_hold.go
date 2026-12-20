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
	// BeginTx took SQLite's writer: from here to the commit is the hold.
	if m, _ := ctx.Value(holdMeterKey{}).(*holdMeter); m != nil {
		start := time.Now()
		defer func() { m.held += time.Since(start) }()
	}
	defer tx.Rollback()
	if err := write(ctx, tx); err != nil {
		return err
	}
	return tx.Commit()
}

// writeSummaryChunks writes count rows in chunks, each its own
// transaction, waiting for the WAL's budget before each.
func (c *Catalog) writeSummaryChunks(ctx context.Context, count int, write func(ctx context.Context, start, end int) error) error {
	return c.writePacedChunks(ctx, &c.summaryPacer, summaryWriteRows, count, true, write)
}

// writePacedChunks writes count rows in chunks of at most limit rows. A
// background writer's chunks on SQLite are sized by p to hold the writer
// for about chunkHoldTarget each (see chunkPacer). A foreground writer's
// (a viewer waits for them) and PostgreSQL's, which locks rows and not
// the database, have limit rows.
func (c *Catalog) writePacedChunks(ctx context.Context, p *chunkPacer, limit, count int, waitWAL bool, write func(ctx context.Context, start, end int) error) error {
	paced := store.DialectOf(c.db) == store.SQLite && store.SQLiteBackgroundWriter(ctx)
	for start := 0; start < count; {
		if waitWAL && count > 1 {
			if err := store.WaitWALBudget(ctx, c.db); err != nil {
				return err
			}
		}
		n := limit
		wctx := ctx
		var m *holdMeter
		if paced {
			n = p.rows(limit)
			m = &holdMeter{}
			wctx = context.WithValue(ctx, holdMeterKey{}, m)
		}
		end := min(start+n, count)
		if err := write(wctx, start, end); err != nil {
			return err
		}
		if m != nil {
			p.observe(end-start, m.held)
		}
		start = end
	}
	return nil
}

// chunkHoldTarget is how long one background catalogue chunk holds
// SQLite's only writer. A viewer's write (a Play saving its release's Parts)
// that arrives meanwhile goes next, so it waits at most about this long
// behind a sync (#1730).
const chunkHoldTarget = 50 * time.Millisecond

// chunkPacerStartRows is the size of a pacer's first chunk, before it has
// measured a hold.
const chunkPacerStartRows = 8

// chunkPacer sizes a kind of chunk so that its transaction holds SQLite's
// writer for about chunkHoldTarget, whatever a row costs on this database
// and disk. A row's cost varies a hundredfold between a small catalogue
// on an SSD and a large one on a busy NAS, so a fixed row count held the
// writer for 4 s per chunk on the second (#1730). The pacer takes the
// median hold per row of the last chunks it sized: one chunk that met a
// disk stall does not shrink the next ones to a row.
type chunkPacer struct {
	mu     sync.Mutex
	perRow [chunkPacerWindow]time.Duration
	n      int
}

const chunkPacerWindow = 9

func (p *chunkPacer) rows(limit int) int {
	p.mu.Lock()
	var recent []time.Duration
	for _, d := range p.perRow[:min(p.n, chunkPacerWindow)] {
		recent = append(recent, d)
	}
	p.mu.Unlock()
	if len(recent) == 0 {
		return max(1, min(limit, chunkPacerStartRows))
	}
	slices.Sort(recent)
	per := max(recent[len(recent)/2], time.Microsecond)
	return max(1, min(limit, int(chunkHoldTarget/per)))
}

func (p *chunkPacer) observe(rows int, held time.Duration) {
	if rows <= 0 || held <= 0 {
		return
	}
	p.mu.Lock()
	p.perRow[p.n%chunkPacerWindow] = held / time.Duration(rows)
	p.n++
	p.mu.Unlock()
}

// holdMeter sums the writer holds of the chunk transactions run with it in
// their context.
type holdMeter struct{ held time.Duration }

type holdMeterKey struct{}
