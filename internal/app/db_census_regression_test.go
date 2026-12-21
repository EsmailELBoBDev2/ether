package app

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/perftrace"
	"github.com/braedonsaunders/ether/internal/store"
)

// regressionTickerOrigin names the deliberate regression below.
const regressionTickerOrigin = "deliberate regression: a write transaction every second"

// startWriteTicker brings back beta 8's flows loop on the idle server: a
// write transaction every second with nothing to write, begun as any loop
// begins one, without asking for a background turn.
func startWriteTicker(t *testing.T, s *idleServer) {
	ctx := perftrace.WithOrigin(s.ctx, regressionTickerOrigin)
	go func() {
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
			tx, err := s.a.db.BeginTx(ctx, nil)
			if err != nil {
				continue
			}
			var n int
			_ = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM schema_migrations WHERE component=''`).Scan(&n)
			_ = tx.Commit()
		}
	}()
}

// TestDatabaseCensusCatchesABackgroundWriter proves the two gates above
// still catch the bug they were written for: with beta 8's one-second write
// ticker back, both fail and name it.
func TestDatabaseCensusCatchesABackgroundWriter(t *testing.T) {
	backend := censusBackend(t)
	settle := censusMinutes(t, dbCensusSettleEnv, 10)
	const window = 5 * time.Minute
	scale := censusScales[0]
	named := func(t *testing.T, gate string, failures []string) {
		t.Helper()
		for _, f := range failures {
			if strings.Contains(f, regressionTickerOrigin) {
				t.Logf("%s caught it: %s", gate, f)
				return
			}
		}
		t.Errorf("%s did not name the one-second write ticker; its failures were:\n%s", gate, strings.Join(failures, "\n"))
	}
	t.Run("idle", func(t *testing.T) {
		c := runIdleCensus(t, backend, scale, settle, window, startWriteTicker)
		named(t, "the idle census", idleCensusFailures(c))
	})
	t.Run("upgrade", func(t *testing.T) {
		c := runUpgradeCensus(t, backend, scale, settle, window, startWriteTicker)
		named(t, "the upgrade gate", upgradeCensusFailures(c))
		if backend == "sqlite" && !slices.ContainsFunc(c.origins, func(o store.CensusOrigin) bool {
			return o.Origin == regressionTickerOrigin && o.QueuedBehindIndexBuild > 0
		}) {
			t.Errorf("the SQLite census did not record the one-second write ticker queueing behind %s", c.index)
		}
	})
}
