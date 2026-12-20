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
