package store

import (
	"context"
	"database/sql"
	"os"
	"sync"
	"testing"
)

// Background chunks that commit back to back, with a reader reading all the
// while, keep the WAL within its budget plus one chunk: a chunk that leaves
// the WAL over budget holds the next background turn until the WAL has been
// truncated. A reader on an older snapshot holds the background turns, not
// foreground writes or reads. The test measures WAL sizes only, never time.
func TestBackgroundChunksKeepWALWithinBudget(t *testing.T) {
	const (
		budget = 1 << 20
		rows   = 32 // one page each
	)
	ctx := context.Background()
	db, err := Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	gate := gateOfDB(ctx, db)
	if gate == nil || gate.walPath == "" {
		t.Fatal("database file has no writer gate")
	}
	gate.walBudget.Store(budget)
	walSize := func() int64 {
		st, err := os.Stat(gate.walPath)
		if err != nil {
			return 0
		}
		return st.Size()
	}
	var pageSize int64
	if err := db.QueryRowContext(ctx, `PRAGMA page_size`).Scan(&pageSize); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `CREATE TABLE wal_chunks(id INTEGER PRIMARY KEY, v BLOB NOT NULL)`); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var starts []int64 // the WAL at the start of each background turn
	var peak int64     // the largest WAL seen
	observe := func(size int64) {
		mu.Lock()
		peak = max(peak, size)
		mu.Unlock()
	}
	chunk := func() error {
		err := RunChunkTx(ctx, db, func(tx *sql.Tx) error {
			size := walSize()
			mu.Lock()
			starts = append(starts, size)
			mu.Unlock()
			_, err := tx.ExecContext(ctx, `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<?)
				INSERT INTO wal_chunks(v) SELECT zeroblob(3000) FROM n`, rows)
			return err
		})
		observe(walSize())
		return err
	}
	// One chunk alone measures what a chunk adds. A later chunk may also
	// write a few more interior and pointer-map pages of a larger table.
	before := walSize()
	if err := chunk(); err != nil {
		t.Fatal(err)
	}
	bound := int64(budget) + walSize() - before + 8*(pageSize+24)

	// Back to back: three background writers, with a reader that never
	// stops, so there is never a gap for a checkpoint between chunks.
	const writers, perWriter = 3, 40
	stop := make(chan struct{})
	readerDone := make(chan error, 1)
	go func() {
		for {
			select {
			case <-stop:
				readerDone <- nil
				return
			default:
			}
			var n int
			if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM wal_chunks`).Scan(&n); err != nil {
				readerDone <- err
				return
			}
			observe(walSize())
		}
	}()
	errs := make(chan error, writers)
	for range writers {
		go func() {
			for range perWriter {
				if err := chunk(); err != nil {
					errs <- err
					return
				}
			}
			errs <- nil
		}()
	}
	for range writers {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	close(stop)
	if err := <-readerDone; err != nil {
		t.Fatal(err)
	}
	if written := int64(writers*perWriter*rows) * pageSize; written < 8*budget {
		t.Fatalf("the chunks wrote %d bytes, too little to test a %d-byte budget", written, budget)
	}
	// Let a hold the last chunk began end before the next phase.
	if held := walHoldOf(gate); held != nil {
		<-held
	}

	// A reader on a snapshot the WAL still holds keeps it from being
	// truncated: chunks run until the WAL is over budget, then background
	// turns are held. The phase starts from an empty WAL, so the reader's
	// snapshot is in the WAL.
	if err := CheckpointFull(ctx, db); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO wal_chunks(v) VALUES (zeroblob(10))`); err != nil {
		t.Fatal(err)
	}
	reader, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	if _, err := reader.ExecContext(ctx, `BEGIN`); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM wal_chunks`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	for i := 0; walHoldOf(gate) == nil; i++ {
		if size := walSize(); size > budget || int64(i) > 2*budget/(rows*pageSize) {
			t.Fatalf("WAL of %d bytes after %d chunks, over its %d-byte budget, and background turns are not held", size, i, budget)
		}
		if err := chunk(); err != nil {
			t.Fatal(err)
		}
	}
	held := walHoldOf(gate)
	// Foreground writes and reads do not wait for the WAL: the reader
	// still pins it, so neither could finish if they did.
	if _, err := db.ExecContext(ctx, `INSERT INTO wal_chunks(v) VALUES (zeroblob(10))`); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM wal_chunks`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	// The next background chunk waits for the reader and the truncate:
	// it must start with the WAL within budget.
	queued := make(chan error, 1)
	go func() { queued <- chunk() }()
	if _, err := reader.ExecContext(ctx, `ROLLBACK`); err != nil {
		t.Fatal(err)
	}
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-queued; err != nil {
		t.Fatal(err)
	}
	<-held

	mu.Lock()
	defer mu.Unlock()
	for i, size := range starts {
		if size > budget {
			t.Errorf("background chunk %d started with a %d-byte WAL, over the %d-byte budget", i, size, budget)
		}
	}
	if peak > bound {
		t.Errorf("WAL reached %d bytes; budget %d plus one chunk is %d", peak, budget, bound)
	}
}

// walHoldOf is closed when the gate's hold on chunk turns ends, nil when
// there is no hold.
func walHoldOf(g *writeGate) chan struct{} {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.walHold == nil {
		return nil
	}
	return g.walHold.done
}
