package app

import (
	"context"
	"testing"

	"github.com/braedonsaunders/ether/internal/store"
)

// homeCachedStatements bounds a Home served from its cache. The cache still
// checks the viewer, the policy and the listing revisions.
const homeCachedStatements = 30

// homeAdmissionReads bounds Local folders admission reads for one screen:
// a few per library scope, never one per card.
const homeAdmissionReads = 16

// TestHomeDuringUpgradeIsConstantAndCached opens a beta 7 library at two
// sizes as a server does, so the upgrade work that follows the size of the
// data is still pending, and reads every client's Home before any of it
// runs. No recommendation model is built beforehand either.
//
//   - A cold Home reads the same number of statements and about the same
//     number of rows at both sizes: nothing is read per title or per hub.
//   - Local folders admission is read once per set of cards, not per card.
//   - Once the work the first read started has finished, repeats are served
//     from the cache, also when that Home is partial because some of its
//     inputs are still pending.
func TestHomeDuringUpgradeIsConstantAndCached(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a beta 7 library ten times the base size")
	}
	type measured struct {
		cold      homeUpgradeRead
		admission int64
	}
	sizes := []int{1, 10}
	byScale := map[int]map[string]measured{}
	for _, scale := range sizes {
		f := newHomeUpgradeFixture(t, scale, false)
		ctx := context.Background()
		if !store.OnlineUpgrade(ctx, f.a.db).Pending() {
			t.Fatalf("size %d: the upgrade left nothing pending; the fixture no longer exercises it", scale)
		}
		byScale[scale] = map[string]measured{}
		for _, route := range f.routes {
			cold := f.read(t, route)
			// The first read can start a library pool or model build whose
			// publication is an event a partial Home is rebuilt on. Allow
			// for those; a Home rebuilt on every read never settles.
			var reads []int64
			cached := false
			for range 8 {
				r := f.read(t, route)
				reads = append(reads, r.stmts)
				if n := len(reads); n >= 2 && reads[n-1] == reads[n-2] && reads[n-1] <= homeCachedStatements {
					cached = true
					break
				}
			}
			t.Logf("size %d %s %s: cold %d statements %d rows (%d admission), then %v",
				scale, route.name, route.path, cold.stmts, cold.rows, localAdmissionReads(cold.statements), reads)
			if !cached {
				t.Errorf("size %d %s %s was not served from the cache: %d statements cold, then %v", scale, route.name, route.path, cold.stmts, reads)
			}
			byScale[scale][route.path] = measured{cold: cold, admission: localAdmissionReads(cold.statements)}
		}
		if !store.OnlineUpgrade(ctx, f.a.db).Pending() {
			t.Fatalf("size %d: the upgrade finished while Home was read; the reads were not measured mid-upgrade", scale)
		}
	}
	small, large := byScale[sizes[0]], byScale[sizes[1]]
	for path, s := range small {
		l := large[path]
		// A few statements move with the data (an extra page of a cursor);
		// work per title or per hub moves by hundreds.
		if l.cold.stmts > s.cold.stmts+3 {
			t.Errorf("%s: cold Home grew with the library: %d statements at 1×, %d at 10×", path, s.cold.stmts, l.cold.stmts)
		}
		if l.cold.rows > s.cold.rows+s.cold.rows/5+50 {
			t.Errorf("%s: cold Home rows grew with the library: %d at 1×, %d at 10×", path, s.cold.rows, l.cold.rows)
		}
		if s.admission > homeAdmissionReads || l.admission > homeAdmissionReads {
			t.Errorf("%s: Local folders admission is read per card: %d statements at 1×, %d at 10×", path, s.admission, l.admission)
		}
		if l.admission > s.admission {
			t.Errorf("%s: Local folders admission is read per card: %d statements at 1×, %d at 10×", path, s.admission, l.admission)
		}
	}
}
