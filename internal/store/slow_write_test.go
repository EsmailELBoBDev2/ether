package store

import (
	"context"
	"database/sql"
	"testing"
	"testing/synctest"
	"time"
)

// A write that takes longer than its first attempt may take still comes to its end.
func TestASlowWriteComesToItsEnd(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		attempts := 0
		if err := RetryWrite(t.Context(), time.Second, func(ctx context.Context) error {
			if attempts++; attempts > 5 {
				t.Fatal("each attempt is given up in its midst")
			}
			select {
			case <-time.After(1750 * time.Millisecond):
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}); err != nil {
			t.Fatal(err)
		}
	})
}

func TestSlowBookkeepingComesToItsEnd(t *testing.T) {
	db := OpenTest(t)
	if DialectOf(db) != Postgres {
		t.Skip("SQLite answers from its own file")
	}
	defer TrackBookkeeping(db)()
	attempts, written := make(chan int, 100), make(chan struct{})
	QueueBookkeeping(db, BookkeepingKey{Kind: "slow"}, BookkeepingWrite{
		Apply: func(ctx context.Context, tx *sql.Tx) error {
			attempts <- 1
			_, err := tx.ExecContext(ctx, `SELECT pg_sleep(1.75)`)
			return err
		},
		Committed: func() { close(written) },
	})
	for range 8 {
		select {
		case <-attempts:
		case <-written:
			return
		}
	}
	t.Fatal("each attempt is given up in its midst")
}
