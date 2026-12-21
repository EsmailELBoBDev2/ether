package store

import (
	"context"
	"testing"
	"time"
)

func TestUpgradeStepProgressEstimatesOnlyMeasuredWork(t *testing.T) {
	ctx := context.Background()
	db := OpenTest(t)
	if _, err := db.ExecContext(ctx, `CREATE TABLE measured(id INTEGER PRIMARY KEY, value INTEGER);
		INSERT INTO measured VALUES (1,1),(3,0),(4,0),(100,0);
		CREATE INDEX measured_full ON measured(value);
		CREATE INDEX measured_partial ON measured(value) WHERE value=1;
		ANALYZE measured;
		UPDATE sqlite_stat1 SET stat='900 1' WHERE idx='measured_partial';`); err != nil {
		t.Fatal(err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	var sample upgradeRowSample
	sample.measure(ctx, tx, "measured", 1, true)
	if sample.estimated != 4 {
		t.Fatalf("total is %d, want 4 from the full index, excluding the partial one", sample.estimated)
	}
	var progress upgradeRowProgress
	start := time.Now()
	progress.commit(sample, start)
	progress.commit(upgradeRowSample{rows: 1}, start.Add(15*time.Second))
	if got := progress.view(start.Add(15 * time.Second)); got.RowsDone != 2 || got.ETASeconds != 0 {
		t.Fatalf("early progress = %+v", got)
	}
	progress.commit(upgradeRowSample{rows: 1}, start.Add(30*time.Second))
	if got := progress.view(start.Add(30 * time.Second)); got.RowsDone != 3 || got.EstimatedRows != 4 || got.ETASeconds != 15 {
		t.Fatalf("estimated progress = %+v", got)
	}
	if got := progress.view(start.Add(2 * time.Minute)); got.ETASeconds != 0 {
		t.Fatalf("stale progress gave an ETA: %+v", got)
	}
	progress.commit(upgradeRowSample{rows: 1, complete: true}, start.Add(2*time.Minute))
	if got := progress.view(start.Add(2 * time.Minute)); got.RowsDone != 4 || got.ETASeconds != 0 {
		t.Fatalf("finished copy progress = %+v", got)
	}
	var resumed upgradeRowProgress
	resumed.commit(upgradeRowSample{rows: 1}, start)
	resumed.commit(upgradeRowSample{rows: 2}, start.Add(time.Minute))
	if got := resumed.view(start.Add(time.Minute)); got.RowsDone != 3 ||
		!got.SinceOpen || got.EstimatedRows != 0 || got.ETASeconds != 0 {
		t.Fatalf("partial work was presented as a whole-copy count: %+v", got)
	}
}
