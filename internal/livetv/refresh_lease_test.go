package livetv

import (
	"errors"
	"testing"
	"time"

	_ "github.com/braedonsaunders/ether/internal/cluster" // the table of servers
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

// A process that is gone leaves its lease behind. An owner's edit waits for it no longer
// than for a refresh that runs, and one that runs is waited for, here and on another server.
func TestARefreshThatIsGoneHoldsNobodyUp(t *testing.T) {
	db := store.OpenTest(t)
	clock := &testClock{now: guideTestNow}
	here, there := &Service{o: Options{DB: db, Now: clock.Now}}, &Service{o: Options{DB: db, Now: clock.Now}}
	free := func(s *Service, when string, want bool) {
		t.Helper()
		lease, err := s.acquireRefreshWait(t.Context(), "home", 0)
		if err != nil && !errors.Is(err, core.ErrNotAvailable) {
			t.Fatalf("%s: %v", when, err)
		}
		if (err == nil) != want {
			t.Errorf("%s: free %t, want %t", when, err == nil, want)
		}
		if lease != nil {
			lease.release()
		}
	}
	gone, err := there.acquireRefresh(t.Context(), "home")
	if err != nil {
		t.Fatal(err)
	}
	defer gone.release()
	for at := time.Duration(0); at < 10*time.Minute; at += refreshLeaseKeep {
		clock.Set(guideTestNow.Add(at))
		if err := gone.keep(t.Context()); err != nil {
			t.Fatal(err)
		}
		free(here, "while it is kept", false)
	}
	clock.Set(clock.Now().Add(ownerEditLeaseWait))
	free(here, "after nobody kept it for as long as an edit waits", true)

	// What Ether 0.4.2 wrote stands for half an hour. It counts while a server runs that
	// ran when it was written.
	taken := clock.Now()
	var seen int64
	if seen, err = store.ClockMillis(t.Context(), store.DialectOf(db), db); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name    string
		started time.Time
		seen    int64
		free    bool
	}{
		{"no server registers", time.Time{}, 0, true},
		{"its server runs", taken.Add(-time.Hour), seen, false},
		{"its server was started again", taken.Add(time.Second), seen, true},
		{"its server was not seen for a while", taken.Add(-time.Hour), seen - (10 * time.Minute).Milliseconds(), true},
	} {
		if _, err := db.ExecContext(t.Context(), `INSERT INTO livetv_refresh_leases(id,holder,until_ms) VALUES(?,?,?)`, "home", "0123456789abcdef0123456789abcdef", taken.Add(wholeLeaseTime).UnixMilli()); err != nil {
			t.Fatal(err)
		}
		if tc.seen != 0 {
			if _, err := db.ExecContext(t.Context(), `INSERT INTO cluster_nodes(id,started_at,last_seen) VALUES(?,?,?)`, "node", tc.started.UnixMilli(), tc.seen); err != nil {
				t.Fatal(err)
			}
		}
		free(here, tc.name, tc.free)
		for _, q := range []string{`DELETE FROM livetv_refresh_leases`, `DELETE FROM cluster_nodes`} {
			if _, err := db.ExecContext(t.Context(), q); err != nil {
				t.Fatal(err)
			}
		}
	}
}
