package debrid

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

// refuse answers an add with each provider's own refusal of that
// torrent, as its adapter classifies it: Real-Debrid's add decline (451),
// a blocked or infringing torrent, a too-large torrent (TorBox), a
// refused add (Debrid-Link).
func (f *lifecycleAccount) refuse(w http.ResponseWriter) {
	switch f.kind {
	case "realdebrid":
		w.WriteHeader(http.StatusUnavailableForLegalReasons)
		fmt.Fprint(w, `{"error":"infringing_file","error_code":35}`)
	case "alldebrid":
		fmt.Fprint(w, `{"status":"error","error":{"code":"MAGNET_INFRINGING_FILE","message":"blocked"}}`)
	case "torbox":
		fmt.Fprint(w, `{"success":false,"error":"DOWNLOAD_TOO_LARGE","detail":"too large for this plan"}`)
	case "debridlink":
		fmt.Fprint(w, `{"success":false,"error":"notAddTorrent"}`)
	case "offcloud":
		fmt.Fprint(w, `{"error":"blocked (dmca)"}`)
	case "torrin":
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprint(w, `{"error":"content blocked by safety policy"}`)
	default: // premiumize; Debridge has no refusal answer and reads this as an unexpected status
		w.WriteHeader(http.StatusUnavailableForLegalReasons)
		fmt.Fprint(w, `{}`)
	}
}

// keepAll switches every Keep class on: the admission rules are tested
// with adds on, since with them off nothing is ever sent.
func keepAll(s *Service) *Service {
	s.keepAdds.set(true, "realdebrid", "alldebrid", "torbox", "debridlink", "offcloud", "premiumize", "torrin", "debridge", "plugin")
	return s
}

// playState is the state Ether's own Play reads before an add on the
// account, for the given hashes: the account's add pause and its
// refusal count, every remembered refusal of a hash (in memory and in
// the account's answers), the Real-Debrid add wait, ladder and marks,
// and the account cooldown. Allowance windows are not in it: they are
// shared on purpose (see keepSharedState).
func playState(t *testing.T, s *Service, now time.Time, hashes ...string) string {
	t.Helper()
	e := s.active()[0]
	var b strings.Builder
	e.mu.Lock()
	fmt.Fprintf(&b, "pause=%v refusals=%d failures=%d breaker=%q;", e.addsUntil.After(now), e.addRefusals, e.failures, e.state)
	e.mu.Unlock()
	for _, h := range hashes {
		if s.refusedFor(e.config().ID, h) {
			fmt.Fprintf(&b, " refused:%s", h[:6])
		}
		if s.KnownUncached(h) {
			fmt.Fprintf(&b, " uncached:%s", h[:6])
		}
		if e.api == nil {
			continue
		}
		if a := e.api.answer(t.Context(), answerKey{hash: h}, now); a.refusal() != nil {
			fmt.Fprintf(&b, " answer:%s=%s", h[:6], a.verdict)
		}
	}
	if p := e.api; p != nil {
		fmt.Fprintf(&b, "; until=%v", p.retryAt().After(now))
		var st rdAddState
		if p.hasRDAddDB() {
			var err error
			if st, err = readRDAddState(t.Context(), p.answers.db, p.identity); err != nil {
				t.Fatal(err)
			}
		} else {
			p.mu.Lock()
			st = p.rdAdds
			p.mu.Unlock()
		}
		fmt.Fprintf(&b, "; rd wait=%v allowPlay=%v rung=%d marks=%d", st.Until.After(now), st.AllowPlay, st.Rung, len(st.Marks))
	}
	return b.String()
}

func keepHash(i int) string { return strings.Repeat(fmt.Sprintf("%02x", 0x10+i), 20) }

// R1: ten Keep refusals in a row on any provider leave Play's next add,
// on the same hash and on another one, neither delayed nor blocked, and
// leave Ether's own Play state exactly as it was.
func TestKeepRefusalsLeavePlayAlone(t *testing.T) {
	for _, kind := range lifecycleKinds {
		for _, side := range []string{"memory", "database"} {
			t.Run(kind+"/"+side, func(t *testing.T) {
				f := newLifecycle(t, kind, "refuse")
				var s *Service
				if side == "database" {
					s = f.service(store.OpenTest(t), nil)
				} else {
					s = f.service(nil, nil)
				}
				keepAll(s)
				if p := s.active()[0].api; p != nil {
					p.rdNow = f.clock.now
				}
				other := strings.Repeat("cd", 20)
				var hashes []string
				for i := range 10 {
					hashes = append(hashes, keepHash(i))
				}
				before := playState(t, s, f.clock.now(), append(hashes, other)...)
				sent := int32(0)
				for i, h := range hashes {
					f.hash.Store(h)
					adds := f.adds.Load()
					_, err := s.AcquireForKeep(t.Context(), s.active()[0].config().ID, KeepAdd{Purpose: KeepPurposeNew, Release: core.Release{Protocol: core.ProtocolTorrent, InfoHash: h, Name: "Film"}, Download: true})
					if err == nil {
						t.Fatalf("Keep add %d was not refused", i)
					}
					sent += f.adds.Load() - adds
					f.clock.add(16 * time.Minute)
					clearWallWindows(t, s)
				}
				if sent != 10 {
					t.Fatalf("%d of ten Keep refusals reached the provider", sent)
				}
				if after := playState(t, s, f.clock.now(), append(hashes, other)...); after != before {
					t.Errorf("Keep refusals changed Play's state:\n before %s\n after  %s", before, after)
				}
				f.state.Store("ready")
				for _, h := range []string{hashes[len(hashes)-1], other} {
					f.hash.Store(h)
					adds := f.adds.Load()
					err := f.run(core.WithExplicitPlay(t.Context()), s)
					if err != nil || f.adds.Load() == adds && kind != "premiumize" {
						t.Errorf("Play on %s after Keep refusals: %v, sent %d", h[:6], err, f.adds.Load()-adds)
					}
				}
			})
		}
	}
}

func TestKeepAdmissionTable(t *testing.T) {
	rel := core.Release{Protocol: core.ProtocolTorrent, InfoHash: testHash, Name: "Film"}
	for _, kind := range lifecycleKinds {
		t.Run(kind, func(t *testing.T) {
			f := newLifecycle(t, kind, "ready")
			s := f.service(nil, nil)
			id := s.active()[0].config().ID
			// Off by default: nothing is sent.
			if _, err := s.AcquireForKeep(t.Context(), id, KeepAdd{Purpose: KeepPurposeNew, Release: rel}); !errors.Is(err, ErrKeepAddsOff) || f.adds.Load() != 0 {
				t.Fatalf("switched off: %v, sent %d", err, f.adds.Load())
			}
			// An unadmitted Keep add is refused at the gate itself.
			// (A Premiumize cache hit adds nothing and is served.)
			if err := f.run(core.WithKeepAdd(t.Context()), s); err == nil && kind != "premiumize" || f.adds.Load() != 0 {
				t.Fatalf("unadmitted Keep add: %v, sent %d", err, f.adds.Load())
			}
			keepAll(s)
			for _, tc := range []struct {
				name string
				req  KeepAdd
				want error
			}{
				{"bad purpose", KeepAdd{Purpose: "play", Release: rel}, nil},
				{"cap", KeepAdd{Purpose: KeepPurposeRestore, Release: rel, Sends: keepSendCap}, ErrKeepSendCap},
				{"backup with the setting off", KeepAdd{Purpose: KeepPurposeNew, Release: rel, Backup: true, Hinted: true}, ErrKeepBackupRefused},
				{"vetoed", KeepAdd{Purpose: KeepPurposeNew, Release: rel, Recheck: func(context.Context) error { return core.ErrNotAvailable }}, core.ErrNotAvailable},
			} {
				_, err := s.AcquireForKeep(t.Context(), id, tc.req)
				if err == nil || tc.want != nil && !errors.Is(err, tc.want) || f.adds.Load() != 0 {
					t.Errorf("%s: %v, sent %d", tc.name, err, f.adds.Load())
				}
			}
		})
	}
}

func TestKeepBackupRule(t *testing.T) {
	kinds := slices.Concat(lifecycleKinds, []string{"plugin:x", "usenet"})
	for _, kind := range kinds {
		for _, setting := range []bool{false, true} {
			for _, hinted := range []bool{false, true} {
				for _, download := range []bool{false, true} {
					want := setting && !download && (kind == "torbox" || kind == "realdebrid" && hinted)
					if got := keepBackupAllowed(setting, kind, hinted, download); got != want {
						t.Errorf("%s setting=%v hinted=%v download=%v: %v, want %v", kind, setting, hinted, download, got, want)
					}
				}
			}
		}
	}
}

// R2: while a Play waits on the account, at its request slots or at its
// pacer, a Keep add makes no provider request at all.
func TestKeepYieldsToWaitingPlay(t *testing.T) {
	for _, kind := range lifecycleKinds {
		for _, where := range []string{"slots", "pacer", "pacer-foreground"} {
			t.Run(kind+"/"+where, func(t *testing.T) {
				f := newLifecycle(t, kind, "ready")
				s := keepAll(f.service(nil, nil))
				e := s.active()[0]
				switch {
				case where == "slots":
					e.sem.mu.Lock()
					e.sem.waiting++
					e.sem.mu.Unlock()
				case e.api == nil:
					t.Skip("no account pacer")
				case where == "pacer":
					e.api.mu.Lock()
					e.api.waiting++
					e.api.mu.Unlock()
				default:
					e.api.mu.Lock()
					e.api.foreground++
					e.api.mu.Unlock()
				}
				_, err := s.AcquireForKeep(t.Context(), e.config().ID, KeepAdd{Purpose: KeepPurposeNew, Release: core.Release{Protocol: core.ProtocolTorrent, InfoHash: testHash, Name: "Film"}})
				if !errors.Is(err, core.ErrWaitingForSlot) || f.requests.Load() != 0 {
					t.Fatalf("Keep with a Play waiting: %v, %d requests", err, f.requests.Load())
				}
			})
		}
	}
}

// Keep's own wait and marks: after a refusal Keep sends nothing more on
// the account until its wait ends, nor the refused release until its mark
// ends, and the state survives a restart (a new service on the same
// database).
func TestKeepOwnWaitsSurviveRestart(t *testing.T) {
	for _, kind := range lifecycleKinds {
		t.Run(kind, func(t *testing.T) {
			if kind == "debridge" {
				t.Skip("Debridge's API has no refusal of an add, only not-cached answers")
			}
			f := newLifecycle(t, kind, "refuse")
			db := store.OpenTest(t)
			s := keepAll(f.service(db, nil))
			id := s.active()[0].config().ID
			add := func(s *Service, h string) error {
				f.hash.Store(h)
				_, err := s.AcquireForKeep(t.Context(), id, KeepAdd{Purpose: KeepPurposeRestore, Release: core.Release{Protocol: core.ProtocolTorrent, InfoHash: h, Name: "Film"}, Download: true})
				return err
			}
			if err := add(s, keepHash(0)); err == nil || f.adds.Load() == 0 {
				t.Fatalf("first Keep add: %v, sent %d", err, f.adds.Load())
			}
			restarted := keepAll(f.service(db, nil))
			st, err := restarted.readKeepState(t.Context(), restarted.active()[0])
			if err != nil || len(st.Marks) != 1 {
				t.Fatalf("Keep state after restart: %+v %v", st, err)
			}
			sent := f.requests.Load()
			if err := add(restarted, keepHash(0)); !errors.Is(err, errKeepMarked) && core.SourceRetryAt(err).IsZero() || f.requests.Load() != sent {
				t.Fatalf("refused release after restart: %v, %d requests", err, f.requests.Load()-sent)
			}
		})
	}
}

func TestKeepRefusalLadders(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	var rd keepAdmissionState
	var waits []time.Duration
	for i, step := range []time.Duration{0, 3 * time.Minute, 6 * time.Minute, 16 * time.Minute, 2*time.Hour + 32*time.Minute} {
		at := now.Add(step)
		rd.keepRDRefusal(keepHash(i), at)
		waits = append(waits, rd.Until.Sub(at))
	}
	if want := []time.Duration{2 * time.Minute, 5 * time.Minute, 15 * time.Minute, 15 * time.Minute, 2 * time.Minute}; !slices.Equal(waits, want) {
		t.Errorf("Real-Debrid Keep waits %v, want %v", waits, want)
	}
	// Only refusals with no wait before them mark: the first and the one
	// after the ladder ended.
	if len(rd.Marks) != 2 || rd.Marks[0].Hash != keepHash(0) || rd.Marks[1].Hash != keepHash(4) {
		t.Errorf("Real-Debrid Keep marks %+v", rd.Marks)
	}
	var other keepAdmissionState
	waits = waits[:0]
	for i := range 6 {
		at := now.Add(time.Duration(i) * time.Minute)
		other.keepRefusal(keepHash(i), at, addRefusedTTL, true)
		waits = append(waits, max(0, other.Until.Sub(at)))
	}
	if want := []time.Duration{0, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 15 * time.Minute, 15 * time.Minute}; !slices.Equal(waits, want) {
		t.Errorf("other Keep waits %v, want %v", waits, want)
	}
}

// R9: generated sequences of Play adds on hashes Keep does not keep, run
// once alone and once with Keep adds (refused and accepted) on other
// hashes in between: Play's results and Play's state are identical.
//
// Shared with Play on purpose, and so left out of playState:
//   - pacer windows: the account's per-minute request and add windows
//     (Keep's sends count in them, Play's never wait on Keep's), and a
//     provider's own throttle answer (429 or Retry-After), which holds
//     every caller because the provider holds every caller;
//   - the provider answer cache: cached, pending and cold answers about a
//     hash are facts about the provider's cache, whoever asked;
//   - the TorBox uncached-add counter and the cache-hint answers and
//     indexer solver results (later steps).
func TestKeepDifferentialPlay(t *testing.T) {
	playStates := []string{"ready", "refuse", "pending", "terminal"}
	keepStates := []string{"refuse", "refuse", "ready", "broken"}
	for _, kind := range lifecycleKinds {
		for _, side := range []string{"memory", "database"} {
			for seed := range uint64(6) {
				t.Run(fmt.Sprintf("%s/%s/%d", kind, side, seed), func(t *testing.T) {
					rng := rand.New(rand.NewPCG(seed, 0x6b656570))
					type step struct {
						keep  bool
						hash  string
						state string
						after time.Duration
					}
					var steps []step
					plays, keeps := 0, 0
					for plays < 6 {
						if keeps < 4 && rng.IntN(2) == 0 {
							steps = append(steps, step{true, keepHash(keeps), keepStates[rng.IntN(len(keepStates))], time.Duration(rng.IntN(300)) * time.Second})
							keeps++
							continue
						}
						h := strings.Repeat(fmt.Sprintf("%02x", 0xa0+rng.IntN(3)), 20)
						steps = append(steps, step{false, h, playStates[rng.IntN(len(playStates))], time.Duration(rng.IntN(300)) * time.Second})
						plays++
					}
					var hashes []string
					for _, st := range steps {
						if !slices.Contains(hashes, st.hash) {
							hashes = append(hashes, st.hash)
						}
					}
					kept := map[string]bool{}
					for _, st := range steps {
						if st.keep {
							kept[st.hash] = true
						}
					}
					run := func(withKeep bool) []string {
						f := newLifecycle(t, kind, "ready")
						f.clock.t = time.Unix(1_800_000_000, 0)
						var s *Service
						if side == "database" {
							s = f.service(store.OpenTest(t), nil)
						} else {
							s = f.service(nil, nil)
						}
						keepAll(s)
						if p := s.active()[0].api; p != nil {
							p.rdNow = f.clock.now
						}
						var out []string
						for _, st := range steps {
							f.state.Store(st.state)
							f.hash.Store(st.hash)
							if st.keep {
								if withKeep {
									_, _ = s.AcquireForKeep(t.Context(), s.active()[0].config().ID, KeepAdd{Purpose: KeepPurposeNew, Release: core.Release{Protocol: core.ProtocolTorrent, InfoHash: st.hash, Name: "Film"}, Download: true})
								}
							} else {
								adds := f.adds.Load()
								err := f.run(core.WithExplicitPlay(t.Context()), s)
								out = append(out, fmt.Sprintf("play %s %s: err=%v sent=%d | %s | %s", st.hash[:4], st.state, err, f.adds.Load()-adds, playState(t, s, f.clock.now(), hashes...), sharedRows(t, s, kept)))
							}
							f.clock.add(st.after)
						}
						return out
					}
					alone, with := run(false), run(true)
					for i := range alone {
						if alone[i] != with[i] {
							a, w := strings.Split(alone[i], "; "), strings.Split(with[i], "; ")
							t.Fatalf("Play step %d differs with Keep running:\n only alone %q\n only with  %q", i,
								slices.DeleteFunc(slices.Clone(a), func(x string) bool { return slices.Contains(w, x) }),
								slices.DeleteFunc(slices.Clone(w), func(x string) bool { return slices.Contains(a, x) }))
						}
					}
				})
			}
		}
	}
}

// keepAdmitted marks ctx as a Keep add that came through the admission
// with its class switched on: the seam for tests of what happens after
// admission (dispatch evidence, yielding, recovery).
func keepAdmitted(ctx context.Context) context.Context {
	sw := &keepSwitch{}
	sw.set(true, "")
	return context.WithValue(core.WithKeepAdd(ctx), keepTicketKey{}, &keepTicket{purpose: KeepPurposeNew, sw: sw})
}

func TestKeepPrivatePayload(t *testing.T) {
	magnet := "magnet:?xt=urn:btih:" + testHash + "&tr=https%3A%2F%2Ftracker.example%2Fannounce%2Fpasskey"
	for _, tc := range []struct {
		name     string
		rel      core.Release
		download bool
		private  bool
	}{
		{"public", core.Release{InfoHash: testHash, MagnetURL: magnet}, true, false},
		{"private release", core.Release{InfoHash: testHash, MagnetURL: magnet, Private: true}, false, true},
		{"private copy seen", core.Release{InfoHash: testHash, MagnetURL: magnet}, false, true},
	} {
		if tc.name == "private copy seen" {
			core.NotePrivateHashes(t.Context(), []string{strings.ToUpper(testHash)})
			t.Cleanup(core.ForgetPrivateHashes)
		}
		base, download := keepPayload(tc.rel, testHash, true)
		if base.Private != tc.private || download != tc.download || tc.private && (base.Magnet != bareMagnet(testHash) || base.torrentData != nil) {
			t.Errorf("%s: private=%v download=%v magnet=%q", tc.name, base.Private, download, base.Magnet)
		}
	}
}

// Switching a class off stops an admitted add at the gate: the switch is
// read after the job's re-check, right before the request, on every kind.
// The re-check runs once per add.
func TestKeepSwitchReadAtGate(t *testing.T) {
	for _, kind := range lifecycleKinds {
		t.Run(kind, func(t *testing.T) {
			f := newLifecycle(t, kind, "ready")
			s := keepAll(f.service(nil, nil))
			id := s.active()[0].config().ID
			rechecks := 0
			_, err := s.AcquireForKeep(t.Context(), id, KeepAdd{Purpose: KeepPurposeNew, Release: core.Release{Protocol: core.ProtocolTorrent, InfoHash: testHash, Name: "Film"},
				Recheck: func(context.Context) error { rechecks++; s.keepAdds.set(false, keepClass(kind)); return nil }})
			if err == nil && kind != "premiumize" || f.adds.Load() != 0 || rechecks > 1 {
				t.Fatalf("add after the class was switched off: %v, sent %d, re-checks %d", err, f.adds.Load(), rechecks)
			}
		})
	}
}

// clearWallWindows empties the account's per-minute request windows,
// which run on the wall clock: the test steps a fake clock 16 minutes
// between adds, and the windows would otherwise still hold the last
// milliseconds' sends.
func clearWallWindows(t *testing.T, s *Service) {
	p := s.active()[0].api
	if p == nil {
		return
	}
	p.mu.Lock()
	p.adds, p.other = nil, nil
	p.mu.Unlock()
	if !p.pacesRDAdds() {
		return
	}
	// Only the minute windows; waits, rungs and marks stay for playState.
	if err := p.updateRDAdds(t.Context(), 0, func(_ context.Context, _ *sql.Tx, st *rdAddState) (bool, error) {
		for _, w := range st.windows() {
			*w = nil
		}
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
}

// sharedTables are the debrid tables Play reads. debrid_keep_admission is
// Keep's own and not among them.
var sharedTables = []string{"debrid_answers", "debrid_claims", "debrid_payloads", "debrid_torrents", "debrid_leases", "debrid_cdn_edges", "debrid_rd_add_pacing"}

// keepAllowed is R9's allowlist: the rows a Keep add may change because
// they are shared with Play on purpose. Everything else in sharedTables
// must be identical with Keep running or not.
//   - Rows about a hash only Keep sent (its own answer, claim, payload or
//     torrent record): Play never asked for that hash in the sequence.
//   - Provider answer cache on a hash only Keep sent: cached, pending,
//     cold and reconcile answers are facts about the provider's cache or
//     the account (an add that may have arrived), whoever asked (accepted
//     by main). Refusal answers (blocked, too large) stay compared.
//   - Provider health in the success direction: a provider answering a
//     Keep add resets the failure count (main's ruling); compared in
//     playState, where Play's own count stays 0 in these sequences.
//   - Real-Debrid's minute windows (Admissions lists) and the row's expiry
//     that follows them: Keep's sends count in the provider's per-minute
//     add budget. Waits, rungs and marks are compared.
func keepAllowed(table string, row map[string]string, keeps map[string]bool) (string, bool) {
	hash := row["info_hash"]
	switch table {
	case "debrid_answers":
		if keeps[hash] {
			switch row["verdict"] {
			case string(answerBlockedHash), string(answerBlockedFile), string(answerTooLarge):
				// A refusal answer is never Keep's to write: compared.
			default:
				return "", false
			}
		}
	case "debrid_claims", "debrid_torrents":
		if keeps[hash] {
			return "", false
		}
		// Random ids and the wall-clock evidence date are not state.
		delete(row, "claim_id")
		delete(row, "evidence")
	case "debrid_payloads":
		for h := range keeps {
			if strings.Contains(row["payload"], h) {
				return "", false
			}
		}
	case "debrid_rd_add_pacing":
		var st rdAddState
		if err := json.Unmarshal([]byte(row["state"]), &st); err == nil {
			for _, w := range st.windows() {
				*w = nil
			}
			b, _ := json.Marshal(st)
			row["state"] = string(b)
		}
		delete(row, "expires_at")
	}
	keys := slices.Sorted(maps.Keys(row))
	var b strings.Builder
	for _, k := range keys {
		fmt.Fprintf(&b, "%s=%s ", k, row[k])
	}
	return b.String(), true
}

// sharedRows is every row of sharedTables, less keepAllowed's, in a
// stable order.
func sharedRows(t *testing.T, s *Service, keeps map[string]bool) string {
	db := s.db
	flushClaims(t, s.claims)
	if db == nil {
		return ""
	}
	var out []string
	for _, table := range sharedTables {
		rows, err := db.QueryContext(t.Context(), "SELECT * FROM "+table)
		if err != nil {
			t.Fatal(err)
		}
		cols, _ := rows.Columns()
		for rows.Next() {
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				t.Fatal(err)
			}
			row := map[string]string{}
			for i, c := range cols {
				if b, ok := vals[i].([]byte); ok {
					row[c] = string(b)
				} else {
					row[c] = fmt.Sprint(vals[i])
				}
			}
			if line, ok := keepAllowed(table, row, keeps); ok {
				out = append(out, table+": "+line)
			}
		}
		if err := rows.Close(); err != nil {
			t.Fatal(err)
		}
	}
	slices.Sort(out)
	return strings.Join(out, "; ")
}

func TestKeepAdmissionPrune(t *testing.T) {
	db := store.OpenTest(t)
	f := newLifecycle(t, "torbox", "ready")
	s := f.service(db, nil)
	now := f.clock.now()
	for account, expires := range map[string]time.Time{"old": now.Add(-pruneMargin - time.Minute), "live": now.Add(time.Hour)} {
		if _, err := db.ExecContext(t.Context(), `INSERT INTO debrid_keep_admission(account,state,expires_at) VALUES(?,?,?)`, account, "{}", expires.Unix()); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Prune(t.Context()); err != nil {
		t.Fatal(err)
	}
	var left []string
	rows, err := db.QueryContext(t.Context(), `SELECT account FROM debrid_keep_admission`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var a string
		if err := rows.Scan(&a); err != nil {
			t.Fatal(err)
		}
		left = append(left, a)
	}
	if !slices.Equal(left, []string{"live"}) {
		t.Fatalf("rows after prune: %v", left)
	}
}

// Provider health: a provider answering a Keep add is a fact about the
// provider and resets the failure count Play's breaker reads; a Keep add
// that fails never counts against the provider for Play.
func TestKeepAddsAndProviderHealth(t *testing.T) {
	health := func(e *entry) (int, string) {
		e.mu.Lock()
		defer e.mu.Unlock()
		return e.failures, e.state
	}
	for _, kind := range lifecycleKinds {
		t.Run(kind, func(t *testing.T) {
			f := newLifecycle(t, kind, "broken")
			s := keepAll(f.service(nil, nil))
			e := s.active()[0]
			add := func(h string) error {
				f.hash.Store(h)
				_, err := s.AcquireForKeep(t.Context(), e.config().ID, KeepAdd{Purpose: KeepPurposeNew, Release: core.Release{Protocol: core.ProtocolTorrent, InfoHash: h, Name: "Film"}, Download: kind != "torbox"})
				f.clock.add(16 * time.Minute)
				clearWallWindows(t, s)
				return err
			}
			for i := range 4 {
				if err := add(keepHash(i)); err == nil {
					t.Fatal("broken provider answered")
				}
			}
			if failures, state := health(e); failures != 0 || state != "" || f.adds.Load() == 0 {
				t.Fatalf("Keep failures counted for Play: failures=%d state=%q (sent %d)", failures, state, f.adds.Load())
			}
			// The success direction is shared.
			e.mu.Lock()
			e.failures = 2
			e.mu.Unlock()
			f.state.Store("ready")
			if err := add(keepHash(9)); err != nil {
				t.Fatal(err)
			}
			if failures, _ := health(e); failures != 0 {
				t.Fatalf("a Keep success left Play's failure count at %d", failures)
			}
		})
	}
}
