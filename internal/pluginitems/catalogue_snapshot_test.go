package pluginitems

import (
	"context"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/store"
)

func TestCatalogueSnapshotReadsProjectionReceiptsOnItsOwnConnection(t *testing.T) {
	s, db := openTestService(t, Options{})
	previous := db.Stats().MaxOpenConnections
	db.SetMaxOpenConns(1)
	defer db.SetMaxOpenConns(previous)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	read, done, err := s.beginCatalogueRead(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	read, stats := store.WithQueryStats(read)
	if !s.titleGenresIndexed(read) {
		t.Fatalf("genre projection unavailable in snapshot: %v", ctx.Err())
	}
	for _, receipt := range []migrationReceipt{
		{titleGenreBackfill, 1}, {projectedTextSeek, 1}, {titleRankProjectionBackfill, 1},
		{shelfProjectionBackfill, 2}, {shelfProjectionBackfill, 3},
	} {
		for _, version := range []int{receipt.version, 999999, receipt.version} {
			ready, err := s.catalogueApplied(read, receipt.component, version)
			if err != nil || ready != (version == receipt.version) {
				t.Fatalf("%s/%d ready=%t error=%v", receipt.component, version, ready, err)
			}
		}
	}
	// The five applied receipts and four distinct missing receipts are each read once.
	if got := stats.Reads(); got != 9 {
		t.Fatalf("receipt reads = %d, want 9", got)
	}
	t.Logf("receipt reads = %d", stats.Reads())
}

func TestShelfSnapshotReadsGenreReceiptWithRevision(t *testing.T) {
	s, db := openTestService(t, Options{})
	previous := db.Stats().MaxOpenConnections
	db.SetMaxOpenConns(1)
	defer db.SetMaxOpenConns(previous)
	for _, tc := range []struct {
		name  string
		ready bool
	}{
		{name: "backfill complete", ready: true},
		{name: "backfill pending"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			if !tc.ready {
				if _, err := db.ExecContext(ctx, `DELETE FROM schema_migrations WHERE component=? AND version=?`, titleGenreBackfill, 1); err != nil {
					t.Fatal(err)
				}
			}
			ctx, stats := store.WithQueryStats(ctx)
			read, done, err := s.beginCatalogueReadWithGenreReceipt(ctx, true)
			if err != nil {
				t.Fatal(err)
			}
			defer done()
			nested, endNested, err := s.beginCatalogueReadWithGenreReceipt(read, true)
			if err != nil {
				t.Fatal(err)
			}
			defer endNested()
			if s.snapshot(nested) != s.snapshot(read) {
				t.Fatal("shelf read replaced the caller's snapshot")
			}
			if ready, err := s.catalogueApplied(nested, titleGenreBackfill, 1); err != nil || ready != tc.ready {
				t.Fatalf("genre receipt ready=%t, error=%v, want ready=%t", ready, err, tc.ready)
			}
			if got := stats.Reads(); got != 1 {
				t.Fatalf("revision and genre receipt reads = %d, want 1", got)
			}
		})
	}
}
