package store

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"weak"
)

// The WAL budget of background writers.
//
// SQLite can start its WAL again from the top only once every frame has been
// copied into the database file and no reader still reads from the WAL. When
// background chunks commit one after another there is never such a moment:
// the copy runs behind the next chunk, and a reader that began before the
// copy ended still holds the WAL. A checkpoint that tried after each chunk
// gave up and the next chunk was admitted all the same, so the file grew by
// everything written (689 MB and 1,074 MB against a 64 MiB budget during an
// online upgrade of a 497k-title library, in chunks of at most 0.61 s).
//
// So the release that ends a background writer's turn measures the WAL. Over
// the budget, the gate holds background turns: background writers queue,
// holding no connection, while foreground writers and readers go on as
// before. The gate's reclaimer copies the WAL (PASSIVE, outside the gate, so
// it never waits on a writer or makes one wait), then takes the writer fence
// without queueing and truncates the WAL (tryReclaimWAL). The release of that
// fence finds the WAL within budget and gives the turn to the background
// writer waiting first.
//
// Nothing polls and nothing sleeps. The reclaimer tries once when the hold
// begins and again after each event that could have stopped it: a writer's
// release (a writer held the fence or added frames), a connection coming
// back to the pool (a reader on an older snapshot has ended), the pre-migrate
// snapshot fence coming down, and the pool closing.

// walPathOf is the WAL of the database file at path. SQLite names the WAL
// after the file it opened, symbolic links resolved.
func walPathOf(path string) string {
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real
	}
	return path + "-wal"
}

// walPastBudget reports whether the WAL file is larger than background
// writers may find it at the start of their turn.
func (g *writeGate) walPastBudget() bool {
	if g == nil || g.walPath == "" {
		return false
	}
	st, err := os.Stat(g.walPath)
	return err == nil && st.Size() > g.walBudget.Load()
}

// holdBackgroundLocked holds background turns while the WAL is over its
// budget and resumes them once it is not, starting the reclaimer if needed.
func (g *writeGate) holdBackgroundLocked(over bool) {
	switch {
	case over && g.walHold == nil:
		g.walHold = make(chan struct{})
		g.walHolding.Store(true)
		if !g.reclaiming {
			g.reclaiming = true
			go g.reclaimWAL()
		}
	case !over && g.walHold != nil:
		g.resumeBackgroundLocked()
	}
}

func (g *writeGate) resumeBackgroundLocked() {
	close(g.walHold)
	g.walHold = nil
	g.walHolding.Store(false)
}

// resumeBackground ends a hold outside a writer's turn. A free gate goes to
// the first waiting background writer at once.
func (g *writeGate) resumeBackground() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.walHold == nil {
		return
	}
	g.resumeBackgroundLocked()
	if g.takeSlotLocked() {
		g.handoffLocked()
	}
}

// kickReclaim tells a running reclaimer to try again. It never blocks.
func (g *writeGate) kickReclaim() {
	if g == nil || !g.walHolding.Load() {
		return
	}
	select {
	case g.walKick <- struct{}{}:
	default:
	}
}

// reclaimWAL runs while background turns are held. It keeps one connection
// of the pool for its attempts, so its own work never reads as a reader
// ending.
func (g *writeGate) reclaimWAL() {
	ctx := context.Background()
	var conn *sql.Conn
	defer func() {
		if conn != nil {
			_ = conn.Close()
		}
	}()
	for {
		g.mu.Lock()
		held := g.walHold
		if held == nil {
			g.reclaiming = false
			g.mu.Unlock()
			return
		}
		g.mu.Unlock()
		if conn == nil {
			// With no open pool on the file there is no writer here to hold.
			db := g.poolDB()
			if db == nil {
				g.resumeBackground()
				continue
			}
			c, err := db.Conn(ctx)
			if err != nil {
				g.resumeBackground()
				continue
			}
			conn = c
		}
		if err := g.reclaimOnce(ctx, conn); err != nil {
			storeLog().Debug("store: could not truncate the WAL for background writers yet", "err", err)
			_ = conn.Close()
			conn = nil
			if g.poolDB() == nil {
				g.resumeBackground()
				continue
			}
		}
		select {
		case <-held:
		case <-g.walKick:
		}
	}
}

// reclaimOnce takes one attempt at a WAL within budget: copy every frame,
// then truncate under the writer fence. A reader on an older snapshot, a
// writer's turn, another checkpoint or the snapshot fence stops it without
// waiting; each of them ends with an event that runs it again.
func (g *writeGate) reclaimOnce(ctx context.Context, conn *sql.Conn) error {
	if !g.walPastBudget() {
		// Truncated by someone else (the runtime checkpointer, another
		// process) or the file is gone.
		g.resumeBackground()
		return nil
	}
	var version int64
	if err := conn.QueryRowContext(ctx, `PRAGMA data_version`).Scan(&version); err != nil {
		return err
	}
	busy, frames, copied, err := walCheckpoint(ctx, conn, "PASSIVE")
	if err != nil {
		return err
	}
	if busy == 0 && frames < 0 {
		// Not in WAL mode: there is no WAL to wait for.
		g.resumeBackground()
		return nil
	}
	if busy != 0 || copied < frames {
		return nil
	}
	// The fence's release measures the truncated WAL and resumes the
	// background turns.
	_, err = tryReclaimWAL(ctx, conn, version)
	return err
}

// poolDB is an open read/write pool on the gate's file.
func (g *writeGate) poolDB() *sql.DB {
	var found *sql.DB
	sqlitePools.Range(func(key, value any) bool {
		if p := value.(*sqliteConns); p.gate == g && !p.isClosed() {
			found = key.(weak.Pointer[sql.DB]).Value()
		}
		return found == nil
	})
	return found
}
