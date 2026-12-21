package app

import (
	"bytes"
	"context"
	"maps"
	"path"
	"slices"
	"strings"
	"testing"

	"github.com/braedonsaunders/ether/internal/store"
	"github.com/braedonsaunders/ether/internal/testutil/perfbudget"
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
			cold := func() homeUpgradeRead {
				if route.name == "plex" && route.path == "/hubs" {
					store.CaptureCallSites(true)
					defer store.CaptureCallSites(false)
				}
				return f.read(t, route)
			}()
			// The first read can start a library pool or model build whose
			// publication is an event a partial Home is rebuilt on. Allow
			// for those; a Home rebuilt on every read never settles.
			var reads []int64
			cached := false
			var previous homeUpgradeRead
			for range 8 {
				r := f.read(t, route)
				reads = append(reads, r.stmts)
				if previous.cacheHit && r.cacheHit && previous.partial == r.partial && bytes.Equal(previous.body, r.body) {
					cached = true
					if warm := max(previous.stmts, r.stmts); warm > homeCachedStatements {
						perfbudget.Exceeded(t, "size %d %s %s: cached Home used %d statements, want at most %d",
							scale, route.name, route.path, warm, homeCachedStatements)
					}
					break
				}
				previous = r
			}
			t.Logf("size %d %s %s: cold %d statements %d rows (%d admission), then %v",
				scale, route.name, route.path, cold.stmts, cold.rows, localAdmissionReads(cold.statements), reads)
			if !cached {
				t.Errorf("size %d %s %s did not serve two consecutive cached reads of the same Home snapshot: %d statements cold, then %v",
					scale, route.name, route.path, cold.stmts, reads)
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
			perfbudget.Exceeded(t, "%s: cold Home grew with the library: %d statements at 1×, %d at 10×", path, s.cold.stmts, l.cold.stmts)
			if path == "/hubs" {
				logColdPlexHubsDifference(t, s.cold, l.cold)
			}
		}
		if l.cold.rows > s.cold.rows+s.cold.rows/5+50 {
			perfbudget.Exceeded(t, "%s: cold Home rows grew with the library: %d at 1×, %d at 10×", path, s.cold.rows, l.cold.rows)
		}
		if s.admission > homeAdmissionReads || l.admission > homeAdmissionReads {
			perfbudget.Exceeded(t, "%s: Local folders admission used %d statements at 1× and %d at 10×, want at most %d", path, s.admission, l.admission, homeAdmissionReads)
		}
		if l.admission > s.admission {
			perfbudget.Exceeded(t, "%s: Local folders admission grew with the library: %d statements at 1×, %d at 10×", path, s.admission, l.admission)
		}
	}
}

func logColdPlexHubsDifference(t *testing.T, small, large homeUpgradeRead) {
	t.Helper()
	t.Logf("/hubs cold responses: 1× partial=%t, 10× partial=%t", small.partial, large.partial)

	type work struct{ calls, rows int64 }
	bySource := map[string][2]work{}
	for i, read := range [2]homeUpgradeRead{small, large} {
		for _, statement := range read.statements {
			// Keep the first source frame and strip any machine-specific path.
			frame, _, _ := strings.Cut(statement.Site, " < ")
			frame = strings.ReplaceAll(frame, `\`, "/")
			source := "(unknown source)"
			if frame != "" {
				if relative, ok := strings.CutPrefix(frame, "internal/"); ok {
					source = "internal/" + relative
				} else if _, relative, ok := strings.Cut(frame, "/internal/"); ok {
					source = "internal/" + relative
				} else {
					source = path.Base(frame)
				}
			}
			pair := bySource[source]
			pair[i].calls += statement.Count
			pair[i].rows += statement.Rows
			bySource[source] = pair
		}
	}
	for _, source := range slices.Sorted(maps.Keys(bySource)) {
		pair := bySource[source]
		if pair[0] != pair[1] {
			t.Logf("/hubs cold %s: 1× %d calls %d rows, 10× %d calls %d rows", source, pair[0].calls, pair[0].rows, pair[1].calls, pair[1].rows)
		}
	}
}
