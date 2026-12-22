package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Filling a large derived table once, in its final order.
//
// A table clustered in an order unrelated to the order its rows are computed
// in is expensive to fill in chunks: each chunk's rows land all over the
// table, and a page is written again for every chunk that touches it. The
// search postings of 540,000 titles took 35.7 GB of log to store 2.9 GB.
//
// SQLiteSideFile computes and sorts the rows in a scratch database beside the
// live one instead, where nobody waits: it reads the live database through a
// read-only attachment and holds no writer. The sorted rows are then appended
// to a new table in short writer turns, each writing its pages once.
//
// The file holds nothing of its own. It is deleted when the work ends, and one
// that a crash left behind is deleted by the next.

// sideFileMaxAge is how old a side file must be before another process's work
// takes it for abandoned.
const sideFileMaxAge = 24 * time.Hour

// SQLiteSideFile is a scratch database beside a live one.
type SQLiteSideFile struct {
	db   *sql.DB
	path string
	conn *sql.Conn
}

// ErrNoSideFile says db has no file to put one beside.
var ErrNoSideFile = errors.New("store: an in-memory database has no side file")

// WithSQLiteSideFile runs work with a new side file of db. Statements run by
// Exec find the live database's tables under their own names.
func WithSQLiteSideFile(ctx context.Context, db *sql.DB, work func(*SQLiteSideFile) error) (err error) {
	var live string
	if err := db.QueryRowContext(ctx, `SELECT file FROM pragma_database_list WHERE name='main'`).Scan(&live); err != nil {
		return err
	}
	if live == "" {
		return ErrNoSideFile
	}
	pattern := live + ".side-*"
	if left, err := filepath.Glob(pattern); err == nil {
		for _, path := range left {
			if info, err := os.Stat(path); err == nil && time.Since(info.ModTime()) > sideFileMaxAge {
				_ = os.Remove(path)
			}
		}
	}
	f, err := os.CreateTemp(filepath.Dir(live), filepath.Base(pattern))
	if err != nil {
		return err
	}
	s := &SQLiteSideFile{db: db, path: f.Name()}
	f.Close()
	defer os.Remove(s.path)
	side, err := sql.Open("sqlite", sqliteFileURI(s.path)+"?_pragma=journal_mode(OFF)&_pragma=synchronous(OFF)&_pragma=cache_size(-65536)&_pragma=threads(2)")
	if err != nil {
		return err
	}
	defer side.Close()
	side.SetMaxOpenConns(1)
	if s.conn, err = side.Conn(ctx); err != nil {
		return err
	}
	defer s.conn.Close()
	if err := s.Exec(ctx, `ATTACH `+quoteText(sqliteFileURI(live)+"?mode=ro")+` AS live`); err != nil {
		return err
	}
	// The attachment's reads end with their statements and nobody is told: a
	// WAL they held may be truncated now (wal_hold.go).
	defer gateOfDB(ctx, db).kickReclaim()
	return work(s)
}

func quoteText(text string) string { return `'` + strings.ReplaceAll(text, `'`, `''`) + `'` }

// Exec runs one statement in the side file. Each read of the live database
// ends with its statement, so a long computation is split into several.
func (s *SQLiteSideFile) Exec(ctx context.Context, query string, args ...any) error {
	if _, err := s.conn.ExecContext(ctx, query, args...); err != nil {
		return fmt.Errorf("side file: %.60s: %w", query, err)
	}
	return nil
}

// QueryRow reads one row in the side file.
func (s *SQLiteSideFile) QueryRow(ctx context.Context, query string, args ...any) *sql.Row {
	return s.conn.QueryRowContext(ctx, query, args...)
}

// Turns runs step in background writer turns of the live database, with the
// side file attached to it read-only as "side", until step reports done. Each
// turn is a chunk (RunChunkTx).
func (s *SQLiteSideFile) Turns(ctx context.Context, step OnlineStep) (err error) {
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer func() {
		// The pool does not get the connection back: a step may have replaced
		// a table that its session's TEMP triggers are on.
		_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		_ = conn.Close()
	}()
	if _, err := conn.ExecContext(ctx, `ATTACH `+quoteText(sqliteFileURI(s.path)+"?mode=ro")+` AS side`); err != nil {
		return err
	}
	for done := false; !done; {
		if err := runChunkTxOn(ctx, s.db, conn, func(tx *sql.Tx) error {
			var err error
			done, err = step(ctx, tx)
			return err
		}); err != nil {
			return err
		}
	}
	return nil
}

// PacedSQLiteTurns gives the turns of a fill a pace: ChunkRows in each says how
// many rows it may take.
func PacedSQLiteTurns(ctx context.Context) (context.Context, func(OnlineStep) OnlineStep) {
	pace := &chunkPace{}
	ctx = withChunkPace(ctx, pace)
	return ctx, func(step OnlineStep) OnlineStep {
		return func(ctx context.Context, tx *sql.Tx) (bool, error) {
			began := time.Now()
			done, err := step(ctx, tx)
			pace.observe(time.Since(began))
			return done, err
		}
	}
}

// BuildSQLiteIndex builds index in a writer turn of its own, as an online
// upgrade builds its own (buildIndexTurn).
func BuildSQLiteIndex(ctx context.Context, db *sql.DB, index SQLiteIndex) error {
	for {
		done, err := buildIndexTurn(ctx, db, index)
		if err != nil || done {
			return err
		}
	}
}
