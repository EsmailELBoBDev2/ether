package debrid

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

// Keep's numbers, per provider kind: each sourced, or no entry (Keep
// cannot be switched on there).
func TestKeepPaceTable(t *testing.T) {
	for _, tc := range []struct {
		kind     string
		hinted   bool
		want     keepPace
		measured bool
	}{
		{config.DebridRealDebrid, true, keepPace{perMinute: 24, spaced: true}, true},
		{config.DebridRealDebrid, false, keepPace{}, true}, // Play's add ledger: 20 s apart
		{config.DebridTorBox, false, keepPace{perMinute: 80, uncachedShare: 30, uncachedTotal: 60}, true},
		{config.DebridOffcloud, false, keepPace{perMinute: 125}, true},
		{config.DebridAllDebrid, false, keepPace{}, true}, // Play's pacing; 15 of 30 active
		{config.DebridDebridLink, false, keepPace{}, false},
		{config.DebridPremiumize, false, keepPace{}, false},
		{config.DebridDebridge, false, keepPace{}, false},
		{config.DebridTorrin, false, keepPace{}, false},
		{"plugin", false, keepPace{}, false},
		{"plugin:x", false, keepPace{}, false}, // a plugin's own kind: the same class
	} {
		got, measured := keepPaceFor(tc.kind, tc.hinted)
		if got != tc.want || measured != tc.measured {
			t.Errorf("%s hinted=%v: %+v measured=%v", tc.kind, tc.hinted, got, measured)
		}
		s := &Service{}
		if err := s.SetKeepAdds(true, tc.kind); (err == nil) != tc.measured || s.keepAdds.enabled(tc.kind) != tc.measured {
			t.Errorf("%s: switching on: %v", tc.kind, err)
		}
	}
	if keepADActiveShare*2 != 30 || keepTorBoxUncachedShare*2 != keepTorBoxUncachedPerHour {
		t.Error("Keep's shares are half of the provider limits")
	}
}

// The allowance per minute, the Real-Debrid cached-add spacing, and that
// both live in the database: another node, or this one after a restart,
// sees them.
func TestKeepAllowanceWindows(t *testing.T) {
	for _, tc := range []struct {
		kind    string
		hinted  bool
		limit   int
		spacing time.Duration
	}{
		{config.DebridTorBox, false, 80, 0},
		{config.DebridOffcloud, false, 125, 0},
		// The owner's spacing of 1 s: the 24 a minute binds before it.
		{config.DebridRealDebrid, true, 24, time.Second},
	} {
		for _, side := range []string{"memory", "database"} {
			t.Run(tc.kind+"/"+side, func(t *testing.T) {
				f := newLifecycle(t, tc.kind, "ready")
				var db = store.OpenTest(t)
				if side == "memory" {
					db = nil
				}
				s := f.service(db, nil)
				spaced := func(s *Service) *Service {
					if p := s.active()[0].api; p != nil && tc.spacing > 0 {
						p.mu.Lock()
						p.hintedAddSpacing = tc.spacing
						p.mu.Unlock()
					}
					return s
				}
				s = spaced(s)
				pace, _ := keepPaceFor(tc.kind, tc.hinted)
				now := f.clock.now()
				step := max(tc.spacing, time.Millisecond)
				for i := range tc.limit {
					if _, err := s.reserveKeepAdd(t.Context(), s.active()[0], pace, false, now.Add(time.Duration(i)*step)); err != nil {
						t.Fatalf("add %d: %v", i, err)
					}
				}
				if tc.spacing > 0 {
					if _, err := s.reserveKeepAdd(t.Context(), s.active()[0], pace, false, now.Add(time.Duration(tc.limit)*step-time.Millisecond)); !errors.Is(err, errKeepPaced) {
						t.Fatalf("inside the spacing: %v", err)
					}
				}
				if side == "database" {
					s = spaced(f.service(db, nil)) // a restart, or another node
				}
				last := now.Add(time.Duration(tc.limit) * step)
				_, err := s.reserveKeepAdd(t.Context(), s.active()[0], pace, false, last)
				if want := now.Add(time.Minute); !errors.Is(err, errKeepPaced) || side == "database" && !core.SourceRetryAt(err).Equal(want) {
					t.Fatalf("add %d: %v, want a wait until %v", tc.limit+1, err, want)
				}
				if side == "memory" {
					return
				}
				if _, err := s.reserveKeepAdd(t.Context(), s.active()[0], pace, false, now.Add(time.Minute)); err != nil {
					t.Fatalf("after the minute: %v", err)
				}
			})
		}
	}
}

// TorBox's 60 uncached adds an hour per key: Keep at most 30, none while
// Play's and Keep's together reach 60. Play's are read from the claims
// record and never limited by Keep's.
func TestKeepTorBoxUncached(t *testing.T) {
	for _, play := range []int{0, 25, 40, 60} {
		t.Run(fmt.Sprint(play), func(t *testing.T) {
			db := store.OpenTest(t)
			f := newLifecycle(t, config.DebridTorBox, "ready")
			s := f.service(db, nil)
			e := s.active()[0]
			now := f.clock.now()
			for i := range play {
				if _, err := db.ExecContext(t.Context(), claimInsert, fmt.Sprintf("play-%d", i), "account", "torbox", e.accountFP(), keepHash(i), "", "", "play", "acquire", "download", 0, "acked", now.Add(-30*time.Minute).UnixMilli()); err != nil {
					t.Fatal(err)
				}
			}
			// Not counted: an hour old, cached-only, refused, ready, another account.
			for i, row := range [][]any{
				{e.accountFP(), 0, "acked", now.Add(-61 * time.Minute)},
				{e.accountFP(), 1, "acked", now},
				{e.accountFP(), 0, "refused", now},
				{"other", 0, "acked", now},
			} {
				if _, err := db.ExecContext(t.Context(), claimInsert, fmt.Sprintf("x-%d", i), "account", "torbox", row[0], keepHash(i), "", "", "play", "acquire", "download", row[1], row[2], row[3].(time.Time).UnixMilli()); err != nil {
					t.Fatal(err)
				}
			}
			counted := play
			if play == 60 {
				// A download add that found the torrent cached is not uncached.
				if _, err := db.ExecContext(t.Context(), `UPDATE debrid_claims SET outcome='ready' WHERE claim_id='play-0'`); err != nil {
					t.Fatal(err)
				}
				counted--
			}
			pace, _ := keepPaceFor(config.DebridTorBox, false)
			sent := 0
			for i := range 40 {
				if _, err := s.reserveKeepAdd(t.Context(), e, pace, true, now.Add(time.Duration(i)*time.Second)); err == nil {
					sent++
				} else if !errors.Is(err, errKeepPaced) {
					t.Fatal(err)
				}
			}
			if want := min(30, 60-counted); sent != want {
				t.Fatalf("with %d uncached Play adds Keep sent %d uncached, want %d", counted, sent, want)
			}
		})
	}
	// Without a database Play's uncached adds cannot be counted: none.
	f := newLifecycle(t, config.DebridTorBox, "ready")
	s := f.service(nil, nil)
	pace, _ := keepPaceFor(config.DebridTorBox, false)
	if _, err := s.reserveKeepAdd(t.Context(), s.active()[0], pace, true, f.clock.now()); !errors.Is(err, errKeepPaced) {
		t.Fatalf("uncached without a database: %v", err)
	}
}

// An add that sent nothing gives its allowance back; one that was sent
// keeps it. Restores (put-backs) take from the same allowance, so they
// trickle instead of bursting.
func TestKeepAllowanceRefundAndRestores(t *testing.T) {
	f := newLifecycle(t, config.DebridOffcloud, "ready")
	s := keepAll(f.service(store.OpenTest(t), nil))
	e := s.active()[0]
	add := func(h string, recheck func(context.Context) error) error {
		f.hash.Store(h)
		_, err := s.AcquireForKeep(t.Context(), e.config().ID, KeepAdd{Purpose: KeepPurposeRestore, Release: core.Release{Protocol: core.ProtocolTorrent, InfoHash: h, Name: "Film"}, Download: true, Recheck: recheck})
		return err
	}
	if err := add(keepHash(0), func(context.Context) error { return errors.New("no longer wanted") }); !errors.Is(err, errKeepVetoed) {
		t.Fatal(err)
	}
	st, _ := s.readKeepState(t.Context(), e)
	if len(st.Sends) != 0 || f.adds.Load() != 0 {
		t.Fatalf("vetoed add kept its allowance: %d, sent %d", len(st.Sends), f.adds.Load())
	}
	if err := add(keepHash(1), nil); err != nil {
		t.Fatal(err)
	}
	st, _ = s.readKeepState(t.Context(), e)
	if len(st.Sends) != 1 || f.adds.Load() != 1 {
		t.Fatalf("sent add: allowance %d, sent %d", len(st.Sends), f.adds.Load())
	}
	// Fill the minute, then one more restore waits.
	if err := s.updateKeepState(t.Context(), e, func(st *keepAdmissionState) bool {
		for len(st.Sends) < keepOffcloudAddsPerMinute {
			st.Sends = append(st.Sends, f.clock.now())
		}
		return true
	}); err != nil {
		t.Fatal(err)
	}
	if err := add(keepHash(2), nil); !errors.Is(err, errKeepPaced) || f.adds.Load() != 1 {
		t.Fatalf("restore past the allowance: %v, sent %d", err, f.adds.Load())
	}
}

// AllDebrid: Keep adds only while fewer than 15 magnets are downloading on
// the account; Play is not limited by it.
func TestKeepAllDebridActiveShare(t *testing.T) {
	for _, downloading := range []int32{14, 15, 29} {
		t.Run(fmt.Sprint(downloading), func(t *testing.T) {
			f := newLifecycle(t, config.DebridAllDebrid, "ready")
			s := keepAll(f.service(nil, nil))
			f.downloading.Store(downloading)
			_, err := s.AcquireForKeep(t.Context(), s.active()[0].config().ID, KeepAdd{Purpose: KeepPurposeNew, Release: core.Release{Protocol: core.ProtocolTorrent, InfoHash: testHash, Name: "Film"}, Download: true})
			if full := downloading >= keepADActiveShare; full != errors.Is(err, errKeepPaced) || full && f.adds.Load() != 0 {
				t.Fatalf("Keep with %d downloading: %v, sent %d", downloading, err, f.adds.Load())
			}
			adds := f.adds.Load()
			f.hash.Store(keepHash(9))
			if err := f.run(core.WithExplicitPlay(t.Context()), s); err != nil && !errors.Is(err, ErrPending) || f.adds.Load() == adds {
				t.Fatalf("Play with %d downloading: %v, sent %d", downloading, err, f.adds.Load()-adds)
			}
		})
	}
}

// Real-Debrid: a Keep add with a cached hint is paced by Keep's own window
// and leaves Play's add ledger as it was; one without a hint is kept 20 s
// apart in Play's ledger, as on beta.
func TestKeepRealDebridLedgers(t *testing.T) {
	for _, hinted := range []bool{true, false} {
		t.Run(fmt.Sprint(hinted), func(t *testing.T) {
			f := newLifecycle(t, config.DebridRealDebrid, "ready")
			s := keepAll(f.service(store.OpenTest(t), nil))
			e := s.active()[0]
			_, err := s.AcquireForKeep(t.Context(), e.config().ID, KeepAdd{Purpose: KeepPurposeNew, Release: core.Release{Protocol: core.ProtocolTorrent, InfoHash: testHash, Name: "Film"}, Hinted: hinted})
			if err != nil || f.adds.Load() != 1 {
				t.Fatalf("Keep add: %v, sent %d", err, f.adds.Load())
			}
			play, err := e.api.readAddAdmission(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			keep, _ := s.readKeepState(t.Context(), e)
			if hinted != (len(play.KeepAdmissions) == 0 && len(keep.Sends) == 1) || !hinted && len(keep.Sends) != 0 {
				t.Fatalf("hinted=%v: Play's ledger %+v, Keep's sends %d", hinted, play, len(keep.Sends))
			}
		})
	}
}

// Shared per-minute add windows (Real-Debrid without a hint; the generic
// window of AllDebrid, Debrid-Link and Torrin) model the provider's own
// rate, so Keep's adds count in them. Keep may fill at most half of one
// (its background share is a third: 4 of 12); Play then sends its burst
// of the other half at once, as it would without Keep.
func TestKeepShareOfSharedWindows(t *testing.T) {
	for _, kind := range []string{config.DebridRealDebrid, config.DebridAllDebrid, config.DebridDebridLink, config.DebridTorrin} {
		t.Run(kind, func(t *testing.T) {
			burst := func(keepFirst bool) (keep int, waited time.Duration) {
				p := &accountPacer{kind: kind, now: time.Now}
				if kind == config.DebridRealDebrid {
					// No spacing, so only the minute window limits Keep.
					p.configureRDAddPace(time.Nanosecond, time.Nanosecond, nil)
				}
				for keepFirst {
					_, release, err := p.reserve(keepAdmitted(t.Context()), true)
					if err != nil {
						if !errors.Is(err, core.ErrWaitingForSlot) && !errors.Is(err, core.ErrBudgetExhausted) {
							t.Fatal(err)
						}
						break
					}
					release()
					keep++
				}
				start := time.Now()
				for range 12 / 2 {
					ctx, cancel := context.WithTimeout(core.WithExplicitPlay(t.Context()), 5*time.Second)
					_, release, err := p.reserve(ctx, true)
					cancel()
					if err != nil {
						t.Fatal(err)
					}
					release()
				}
				return keep, time.Since(start)
			}
			keep, with := burst(true)
			t.Logf("Keep took %d of the 12", keep)
			_, alone := burst(false)
			if keep != 12/3 || with > alone+time.Second {
				t.Fatalf("Keep took %d of 12; Play's burst of 6 took %v after it, %v alone", keep, with, alone)
			}
		})
	}
}
