package debrid

import (
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

// keepLinkRefusalKinds answer a file link with a refusal of that file
// (Real-Debrid's unrestrict, AllDebrid's unlock); the other kinds hand
// out links with the item and have no refusal path at the link.
var keepLinkRefusalKinds = []string{"realdebrid", "alldebrid"}

// keepNoPrivateAddKinds send a private torrent only when the account
// already holds it: they have no cache check, and an add of a private
// torrent needs a cached verdict first.
var keepNoPrivateAddKinds = []string{"realdebrid", "alldebrid"}

// keepHashOnlyNotCached read the refusal of a bare-hash add as "not
// cached": Debrid-Link refuses a hash-only add for a torrent it does not
// hold. A private Keep add is hash-only, so there the answer is a cache
// answer (shared on purpose), not a refusal.
var keepHashOnlyNotCached = []string{"debridlink"}

// keepAmbiguousRefusalKinds leave the hash's unresolved-send window
// (three minutes) after a Keep refusal: a plugin's refusal carries no
// provider status and Debridge has no refusal answer, so the send is not
// proved to have created nothing. A Play on the same hash is then held
// (nothing sent, "temporarily unavailable") until the window ends or a
// listing settles it. The same holds after any Keep send whose outcome is
// unknown (a server or transport error) on every kind.
var keepAmbiguousRefusalKinds = []string{"plugin", "debridge"}

// keepNoRefusalKinds have no refusal answer to an add: Debridge answers
// only cached or not.
var keepNoRefusalKinds = []string{"debridge"}

// health is the provider health Play's breaker reads.
func health(e *entry) string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return fmt.Sprintf("failures=%d breaker=%q", e.failures, e.state)
}

func seedFailures(e *entry, n int) {
	e.mu.Lock()
	e.failures = n
	e.mu.Unlock()
}

// keepRemembered reports whether Keep's own state holds the refusal: a
// mark, a counted refusal or a wait.
func keepRemembered(t *testing.T, s *Service, now time.Time) bool {
	t.Helper()
	st, err := s.readKeepState(t.Context(), s.active()[0])
	if err != nil {
		t.Fatal(err)
	}
	return len(st.Marks) > 0 || st.Refusals > 0 || st.Rung > 0 || st.Until.After(now)
}

// Item: a Keep refusal is classified where the provider answered, before
// any conversion on the way back (a private release's not-cached
// conversion, the answer cache's blocked-hash and blocked-file rewrites).
// One row per kind, public and private, at the add and at the file link:
// the refusal reaches Keep as a refusal, Keep remembers it, and Play's
// state (marks, answers, known-uncached, pause, health) is unchanged.
func TestKeepRefusalBeforeConversion(t *testing.T) {
	for _, kind := range lifecycleKinds {
		for _, private := range []bool{false, true} {
			for _, at := range []string{"add", "link"} {
				for _, side := range []string{"memory", "database"} {
					name := fmt.Sprintf("%s/private=%v/%s/%s", kind, private, at, side)
					t.Run(name, func(t *testing.T) {
						if at == "link" && !slices.Contains(keepLinkRefusalKinds, kind) {
							t.Skip("no refusal path at the link on this kind")
						}
						if slices.Contains(keepNoRefusalKinds, kind) {
							t.Skip("no refusal answer to an add on this kind")
						}
						state := "refuse"
						if at == "link" {
							state = "blockfile"
						}
						if private && slices.Contains(keepNoPrivateAddKinds, kind) && at == "add" {
							t.Skip("no private add on this kind without the account holding it")
						}
						if private && kind == "premiumize" {
							t.Skip("a cached private torrent is served without an add on this kind")
						}
						f := newLifecycle(t, kind, state)
						f.cached.Store(private) // a private torrent is only sent when cached
						held := private && slices.Contains(keepNoPrivateAddKinds, kind)
						f.listed.Store(held) // there: the account holds it, so only its link is asked
						var s *Service
						if side == "database" {
							s = keepAll(f.service(store.OpenTest(t), nil))
						} else {
							s = keepAll(f.service(nil, nil))
						}
						e := s.active()[0]
						seedFailures(e, 2)
						h := keepHash(1)
						f.hash.Store(h)
						before := playState(t, s, f.clock.now(), h)
						_, err := s.AcquireForKeep(t.Context(), e.config().ID, KeepAdd{Purpose: KeepPurposeNew, Release: core.Release{Protocol: core.ProtocolTorrent, InfoHash: h, Name: "Film", Private: private}, Download: true})
						if f.adds.Load() == 0 && !held {
							t.Fatalf("no add sent: %v", err)
						}
						if private && slices.Contains(keepHashOnlyNotCached, kind) {
							if keepRefused(err) || !errors.Is(err, core.ErrNotCached) || keepRemembered(t, s, f.clock.now()) {
								t.Errorf("hash-only add refused: want a not-cached answer, got %v", err)
							}
							return
						}
						if !keepRefused(err) {
							t.Errorf("Keep got %v, not the refusal", err)
						}
						if !keepRemembered(t, s, f.clock.now()) {
							t.Errorf("Keep did not remember its refusal (%v)", err)
						}
						if after := playState(t, s, f.clock.now(), h); after != before {
							t.Errorf("Keep's refusal changed Play's state:\n before %s\n after  %s", before, after)
						}
						// At the link the add itself succeeded: a real success may
						// reset the failure count (the success direction).
						if at == "add" && health(e) != `failures=2 breaker=""` {
							t.Errorf("Keep's refusal moved Play's health: %s", health(e))
						}
						if at == "link" && !healthNoWorse(`failures=2 breaker=""`, health(e)) {
							t.Errorf("Keep's file refusal made Play's health worse: %s", health(e))
						}
					})
				}
			}
		}
	}
}

// Item: the last check before an add leaves (the class still on, no Play
// waiting at the account) runs after all the blocking work of the send,
// right before the request, on every kind. A refused last check leaves
// no unresolved-send record and no claim of a send.
func TestKeepLastCheckBeforeSend(t *testing.T) {
	for _, kind := range lifecycleKinds {
		for _, what := range []string{"switched-off", "play-waiting"} {
			t.Run(kind+"/"+what, func(t *testing.T) {
				f := newLifecycle(t, kind, "pending")
				db := store.OpenTest(t)
				s := keepAll(f.service(db, nil))
				e := s.active()[0]
				fired := 0
				s.keepBeforeSend = func() {
					fired++
					if what == "switched-off" {
						s.keepAdds.set(false, keepClass(kind))
						return
					}
					e.sem.mu.Lock()
					e.sem.waiting++
					e.sem.mu.Unlock()
				}
				_, err := s.AcquireForKeep(t.Context(), e.config().ID, KeepAdd{Purpose: KeepPurposeNew, Release: core.Release{Protocol: core.ProtocolTorrent, InfoHash: testHash, Name: "Film"}, Download: true})
				want := ErrKeepAddsOff
				if what == "play-waiting" {
					want = core.ErrWaitingForSlot
				}
				if fired == 0 || f.adds.Load() != 0 || !errors.Is(err, want) {
					t.Fatalf("last check fired %d times; %v, sent %d", fired, err, f.adds.Load())
				}
				if p := e.api; p != nil {
					p.mu.Lock()
					n := len(p.keepSends)
					p.mu.Unlock()
					if n != 0 {
						t.Errorf("%d unresolved sends left", n)
					}
				}
				flushClaims(t, s.claims)
				var sent int
				if err := db.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM debrid_torrents WHERE claimed_by LIKE 'sent/%'`).Scan(&sent); err != nil {
					t.Fatal(err)
				}
				var claims int
				if err := db.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM debrid_claims WHERE state NOT IN ('not-added','refused')`).Scan(&claims); err != nil {
					t.Fatal(err)
				}
				if sent != 0 || claims != 0 {
					t.Errorf("a refused last check left %d sent claims and %d claim rows", sent, claims)
				}
			})
		}
	}
}

// A refusal Play already learned (a blocked or too-large answer, a
// refused mark) that a Keep add on the same hash meets is Keep's too, from
// the point it is answered from memory: Keep's add writes nothing for Play
// on top of it (no known-uncached mark once Play's own has run out), and
// a private release's conversion does not turn it into a cache answer.
func TestKeepMeetsPlaysRemembered(t *testing.T) {
	for _, kind := range lifecycleKinds {
		for _, private := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/private=%v", kind, private), func(t *testing.T) {
				if slices.Contains(keepNoRefusalKinds, kind) {
					t.Skip("no refusal answer to an add on this kind")
				}
				if private && kind == "premiumize" {
					t.Skip("a cached private torrent is served without an add on this kind")
				}
				if private && slices.Contains(keepHashOnlyNotCached, kind) {
					t.Skip("a refused bare-hash add is a not-cached answer on this kind (shared on purpose)")
				}
				f := newLifecycle(t, kind, "refuse")
				f.cached.Store(private)
				s := keepAll(f.service(store.OpenTest(t), nil))
				e := s.active()[0]
				if err := f.run(core.WithExplicitPlay(t.Context()), s); err == nil {
					t.Fatal("Play's add was not refused")
				}
				// Past Play's own short marks (the fixture's uncached TTL is
				// one second), inside the remembered answer.
				f.clock.add(2 * time.Second)
				clearWallWindows(t, s)
				before := playState(t, s, f.clock.now(), f.cur())
				_, err := s.AcquireForKeep(t.Context(), e.config().ID, KeepAdd{Purpose: KeepPurposeNew, Release: core.Release{Protocol: core.ProtocolTorrent, InfoHash: f.cur(), Name: "Film", Private: private}, Download: kind != "torbox"})
				if after := playState(t, s, f.clock.now(), f.cur()); after != before {
					t.Errorf("Keep on a hash Play saw refused changed Play's state (%v):\n before %s\n after  %s", err, before, after)
				}
			})
		}
	}
}
