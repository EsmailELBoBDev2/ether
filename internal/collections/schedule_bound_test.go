package collections

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/catalog"
	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/perftrace"
	"github.com/braedonsaunders/ether/internal/store"
)

func TestColdCollectionScheduleStaysBoundedAfterGrowth(t *testing.T) {
	const origin = "scheduled maintenance"
	ctx := perftrace.WithOrigin(t.Context(), origin)
	db := store.OpenTest(t)
	boot := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	now := boot
	cat, err := catalog.New(db, nil, config.Catalog{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cat.Close)
	title := seedTestShow(t, cat, 101, "A saved pick", boot.AddDate(0, 0, -1))
	addCollections := func(n int, refresh string, built time.Time) {
		t.Helper()
		spec := fmt.Sprintf(`{"name":"Saved picks","mediaType":"show","refresh":%q,"sources":[{"kind":"titles","keys":[%q]}]}`, refresh, title.Key.String())
		if _, err := db.ExecContext(ctx, `WITH RECURSIVE batch(n) AS (
			SELECT 1 UNION ALL SELECT n+1 FROM batch WHERE n<?
		) INSERT INTO collections_specs(spec_json,last_built_at,build_hash,members_plain)
		SELECT ?,?,'fixture-build',1 FROM batch`, n, spec, built.Unix()); err != nil {
			t.Fatal(err)
		}
	}
	addCollections(24, RefreshWeekly, boot)
	svc, err := New(db, cat, nil, WithNow(func() time.Time { return now }))
	if err != nil {
		t.Fatal(err)
	}
	assertQuiet := func(pass func() int) {
		t.Helper()
		census := store.StartCensus()
		defer census.Stop()
		built := pass()
		census.Stop()
		if built != 0 {
			t.Fatalf("idle pass at %v built %d collections", now, built)
		}
		for _, work := range census.Origins() {
			if work.Origin != origin {
				continue
			}
			if work.Writes != 0 || work.Transactions() != 0 || work.Rows > 4 {
				t.Fatalf("idle pass at %v performed library-sized work: %+v", now, work)
			}
			for _, stmt := range work.SQL {
				if strings.Contains(stmt.SQL, "ORDER BY builtin ASC, id ASC") {
					t.Fatalf("idle pass loaded all collection specs: %s", stmt.SQL)
				}
			}
			return
		}
		t.Fatal("missing scheduled maintenance attribution")
	}
	rebuilds := func() int { return svc.RunDueRebuilds(ctx) }
	maintenance := func() int { return svc.RunDue(ctx) }
	now = boot.Add(15 * time.Minute)
	assertQuiet(rebuilds)

	// Imports from another node only notify this service through the revision.
	addCollections(216, RefreshWeekly, now)
	now = now.Add(15 * time.Minute)
	assertQuiet(rebuilds)
	now = now.Add(15 * time.Minute)
	assertQuiet(maintenance)

	// A stored build from before a backward clock correction is due now.
	// Rebuilding advances the schedule revision because the stamp moves back.
	addCollections(1, RefreshWeekly, now.Add(time.Hour))
	if built := rebuilds(); built != 1 {
		t.Fatalf("future-dated build published %d collections, want 1", built)
	}
	now = now.Add(15 * time.Minute)
	assertQuiet(rebuilds)
	assertQuiet(maintenance)

	addCollections(1, RefreshHourly, now)
	now = now.Add(time.Hour - time.Second)
	assertQuiet(rebuilds)
	now = now.Add(time.Second)
	if built := rebuilds(); built != 1 {
		t.Fatalf("hourly deadline published %d collections, want 1", built)
	}
}
