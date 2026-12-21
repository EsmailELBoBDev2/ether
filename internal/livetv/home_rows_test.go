package livetv

import (
	"database/sql"
	"maps"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/store"
)

func TestLiveHomeTrendingBoundary(t *testing.T) {
	migrationDialects(t, func(t *testing.T, db *sql.DB) {
		ctx := t.Context()
		s := &Service{o: Options{DB: db}}
		now := time.Date(2026, time.December, 20, 12, 20, 0, 0, time.UTC)
		cutoff := now.Add(-7 * 24 * time.Hour).Unix()
		firstFullHour := (cutoff/3600 + 1) * 3600
		exec := func(query string, args ...any) {
			t.Helper()
			if _, err := db.ExecContext(ctx, query, args...); err != nil {
				t.Fatalf("%s: %v", query, err)
			}
		}
		play := func(id, channel string, viewer, start, watched int64, attempt any) {
			t.Helper()
			exec(`INSERT INTO stats_plays(id,user_id,rating_key,username,title,platform,device,decision,
				started,updated,channel_id,watched_ms,attempt_ms) VALUES(?,?,1,'','','','','',?,0,?,?,?)`,
				id, viewer, start, channel, watched, attempt)
		}
		check := func(at time.Time, want map[string]float64) {
			t.Helper()
			_, _, got := s.liveHomeScores(ctx, 1, at)
			if !maps.Equal(got, want) {
				t.Fatalf("trending at %s = %v, want %v", at, got, want)
			}
		}

		play("too-old", "news", 1, cutoff-1, 70_000, nil)
		play("cutoff", "news", 1, cutoff, 30_000, nil)
		play("last-partial", "news", 2, firstFullHour-1, 45_000, nil)
		play("first-full", "news", 2, firstFullHour, 50_000, nil)
		play("current-hour", "sports", 1, now.Unix(), 75_000, nil)
		play("next-hour", "news", 2, now.Truncate(time.Hour).Add(time.Hour).Unix(), 110_000, nil)
		play("attempt", "news", 1, cutoff, 60_000, int64(0))
		play("short", "short", 1, cutoff, 29_999, nil)
		play("vod", "", 1, cutoff, 80_000, nil)
		play("removed", "removed", 1, cutoff, 85_000, nil)

		// Recreate the state after the rollup schema is installed and before
		// the backfill has reached these older plays.
		exec(`DELETE FROM schema_migrations WHERE component='stats_live_home_backfill' AND version=1`)
		exec(`INSERT INTO schema_migration_progress(component,version,cursor) VALUES('stats_live_home_backfill',1,'pending')`)
		exec(`DELETE FROM stats_live_home`)
		check(now, map[string]float64{"news": 125_000, "sports": 75_000, "removed": 85_000})
		// Deleting an old play while its cell is missing makes a negative delta.
		exec(`DELETE FROM stats_plays WHERE id='removed'`)
		check(now, map[string]float64{"news": 125_000, "sports": 75_000})

		if err := store.Migrate(ctx, db); err != nil {
			t.Fatal(err)
		}
		if ready, err := store.Applied(ctx, db, "stats_live_home_backfill", 1); err != nil || !ready {
			t.Fatalf("live Home backfill ready = %v, err = %v", ready, err)
		}
		check(now, map[string]float64{"news": 125_000, "sports": 75_000})
		check(now.Truncate(time.Hour), map[string]float64{"news": 195_000, "sports": 75_000})

		exec(`UPDATE stats_plays SET user_id=2, live_genres='news', watched_ms=35000 WHERE id='cutoff'`)
		exec(`UPDATE stats_plays SET attempt_ms=NULL WHERE id='attempt'`)
		exec(`DELETE FROM stats_plays WHERE id='last-partial'`)
		check(now, map[string]float64{"news": 145_000, "sports": 75_000})

		exec(`UPDATE stats_plays SET started=? WHERE id='cutoff'`, cutoff-1)
		exec(`UPDATE stats_plays SET watched_ms=29999 WHERE id='attempt'`)
		check(now, map[string]float64{"news": 50_000, "sports": 75_000})

		// With only ineligible plays in the leading hour, the complete rollup
		// can skip the raw range while keeping the scores from later hours.
		exec(`DELETE FROM stats_plays WHERE id IN ('cutoff','too-old')`)
		check(now, map[string]float64{"news": 50_000, "sports": 75_000})
	})
}
