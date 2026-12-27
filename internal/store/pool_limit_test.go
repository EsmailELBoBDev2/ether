package store

import (
	"context"
	"database/sql"
	"sync"
	"testing"
	"time"
)

func limitedPool(t *testing.T) *sql.DB {
	t.Helper()
	db, err := Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); RunPoolLimit(ctx, db) }()
	t.Cleanup(func() { cancel(); <-done; db.Close() })
	for deadline := time.Now().Add(5 * time.Second); db.Stats().MaxOpenConnections == 0; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("no limit was set")
		}
	}
	return db
}

func TestPoolLimitReusesConnectionsInABurst(t *testing.T) {
	db := limitedPool(t)
	var wg sync.WaitGroup
	for range 200 {
		wg.Go(func() {
			var n int
			if err := db.QueryRow(`SELECT 1`).Scan(&n); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if s := db.Stats(); s.MaxIdleClosed != 0 {
		t.Fatalf("the burst closed %d connections it had opened", s.MaxIdleClosed)
	}
}

func TestPoolLimitRisesWhenEveryConnectionIsHeld(t *testing.T) {
	db := limitedPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	for range sqliteIdleConns {
		c, err := db.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
	}
	// More readers than one step allows, all waiting before the limit rises.
	var wg sync.WaitGroup
	for range 2 * sqliteIdleConns {
		wg.Go(func() {
			var n int
			if err := db.QueryRowContext(ctx, `SELECT 1`).Scan(&n); err != nil {
				t.Errorf("a read could not pass held connections: %v", err)
			}
		})
	}
	wg.Wait()
}

func TestPoolLimitServesWaitersThatKeepTheirConnection(t *testing.T) {
	db := limitedPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	held := make(chan *sql.Conn, 3*sqliteIdleConns)
	for range cap(held) {
		wg.Go(func() {
			c, err := db.Conn(ctx)
			if err != nil {
				t.Errorf("a waiter was never served: %v", err)
				return
			}
			held <- c
		})
	}
	wg.Wait()
	close(held)
	for c := range held {
		_ = c.Close()
	}
}

func TestPoolLimitGoesBackWhenQuiet(t *testing.T) {
	l := poolLimit{size: sqliteIdleConns}
	for range poolFullTicks {
		l.next(l.size)
	}
	if l.size != 2*sqliteIdleConns {
		t.Fatalf("size = %d while full", l.size)
	}
	for range poolQuietTicks {
		l.next(sqliteIdleConns)
	}
	if l.size != 2*sqliteIdleConns {
		t.Fatalf("size = %d while busy", l.size)
	}
	for range poolQuietTicks {
		l.next(1)
	}
	if l.size != sqliteIdleConns {
		t.Fatalf("size = %d after a quiet spell", l.size)
	}
}
