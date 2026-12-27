package store

import (
	"context"
	"database/sql"
	"time"
)

const (
	poolLimitEvery = 250 * time.Millisecond
	// poolFullTicks is how long every connection may stay taken before more
	// are allowed, and poolQuietTicks how long the pool must be half empty
	// before the limit goes back.
	poolFullTicks  = 2
	poolQuietTicks = 40
)

// RunPoolLimit keeps a SQLite pool to the connections it keeps warm until ctx
// ends. Opening a connection reads the whole schema and SQLite opens one at a
// time, so without a limit a page of images queued to open a connection each,
// and the pool then closed them. Waiting for a warm one is far shorter.
//
// A queued writer holds its connection while it waits for its turn, so a
// fixed limit would let a slow write stop every read. When all connections
// stay taken, the limit rises until there is room again.
func RunPoolLimit(ctx context.Context, db *sql.DB) {
	if db == nil || DialectOf(db) == Postgres || db.Stats().MaxOpenConnections != 0 {
		return
	}
	limit := poolLimit{size: sqliteIdleConns}
	db.SetMaxOpenConns(limit.size)
	defer func() {
		db.SetMaxOpenConns(0)
		db.SetMaxIdleConns(sqliteIdleConns)
	}()
	tick := time.NewTicker(poolLimitEvery)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		before := limit.size
		if limit.next(db.Stats().InUse); limit.size != before {
			db.SetMaxOpenConns(limit.size)
			db.SetMaxIdleConns(limit.size)
			if limit.size > before {
				storeLog().Info("store: every database connection is in use; allowing more", "connections", limit.size)
				serveWaiting(ctx, db, limit.size-before)
			}
		}
	}
}

// serveWaiting opens up to n connections and hands each to a request that is
// already waiting. Raising the limit alone only helps requests that come
// later: database/sql gives a waiting one a connection when one is returned.
func serveWaiting(ctx context.Context, db *sql.DB, n int) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	for range n {
		conn, err := db.Conn(ctx)
		if err != nil {
			return
		}
		_ = conn.Close()
		if db.Stats().Idle > 0 {
			return
		}
	}
}

type poolLimit struct{ size, full, quiet int }

func (l *poolLimit) next(inUse int) {
	if inUse >= l.size {
		l.full++
	} else {
		l.full = 0
	}
	if inUse <= sqliteIdleConns/2 {
		l.quiet++
	} else {
		l.quiet = 0
	}
	switch {
	case l.full >= poolFullTicks:
		l.size += sqliteIdleConns
		l.full = 0
	case l.quiet >= poolQuietTicks:
		l.size = sqliteIdleConns
		l.quiet = 0
	}
}
