package debrid

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"log/slog"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/clusterbus"
	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

// startRun starts one run of the process on a shared database: a
// Real-Debrid account whose deletes are counted, this installation, an
// optional node. It returns once the start's cleanup has run.
func startRun(t *testing.T, db *sql.DB, f *fakeRD, url string, now time.Time, node clusterbus.Node) *Service {
	t.Helper()
	cfg := config.Debrid{CachedOnly: true, RemoveUncached: true, Providers: []config.DebridProvider{{ID: "rd", Kind: config.DebridRealDebrid, APIKey: testKey, Enabled: true}}}
	svc := NewService(cfg, Options{DB: db, InstallID: claimTestInstall, Now: func() time.Time { return now },
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		NewProvider: func(_ config.DebridProvider, o ProviderOptions) (Provider, error) {
			fast := fastOpts(url)
			o.BaseURL, o.PollInterval, o.ReadyPolls, o.RealDebridAddSpacing = fast.BaseURL, fast.PollInterval, fast.ReadyPolls, fast.RealDebridAddSpacing
			return newRealDebrid(testKey, o), nil
		}})
	if node != nil {
		svc.SetCluster(node)
	}
	svc.cleanups.Wait()
	return svc
}

// crashDrops makes the writer lose the named statements, and every "lost"
// follow-up, as a process stopping before them would. The first statement
// (a marker) holds the writer until release, so the add's own writes are
// still queued when the removal is decided.
func crashDrops(t *testing.T, w *claimWriter, kinds ...string) (release func()) {
	t.Helper()
	hold := make(chan struct{})
	entered := make(chan struct{})
	var once sync.Once
	w.beforeWrite = func(ctx context.Context) bool {
		kind, _ := ctx.Value(claimOpKindKey{}).(string)
		if kind == "hold" {
			once.Do(func() { close(entered); <-hold })
			return true
		}
		if kind == "lost" {
			return false
		}
		for _, k := range kinds {
			if kind == k {
				return false
			}
		}
		return true
	}
	w.write("hold", `SELECT 1`)
	<-entered
	return sync.OnceFunc(func() { close(hold) })
}

// firstRun makes a Real-Debrid uncached trial add on svc and stops the
// process at the point the dropped statements describe. deferred is a Play
// with the writer held, so the removal is decided after the claim's writes
// are known; otherwise Keep waits for them (without a time limit here) and
// decides inline.
func firstRun(t *testing.T, svc *Service, deferred bool, drops ...string) {
	t.Helper()
	e := svc.active()[0]
	scope := svc.claimScope(e, testHash, false, true)
	release := crashDrops(t, svc.claims, drops...)
	ctx := core.WithExplicitPlay(t.Context())
	if !deferred {
		release()
		old := keepClaimWait
		keepClaimWait = time.Hour
		t.Cleanup(func() { keepClaimWait = old })
		ctx = core.WithKeepAdd(t.Context())
	}
	req := acquireReq(true)
	req.claims = scope
	req.MayRemove = svc.mayRemove(e.config().ID)
	acq, err := e.p.Acquire(ctx, req)
	if !errors.Is(err, core.ErrNotCached) {
		t.Fatalf("acquire: %v", err)
	}
	scope.settle(acq, err)
	release()
	settleRemovals(t, scope)
	svc.SetCluster(nil)
	svc.Close() // the process stops; nothing after this runs
}

type crashRow struct {
	state, outcome, removeState, removedBy string
	due                                    int64
}

func readCrashRow(t *testing.T, db *sql.DB) crashRow {
	t.Helper()
	var r crashRow
	if err := db.QueryRow(`SELECT state, outcome, remove_state, removed_by, cleanup_due FROM debrid_claims`).Scan(&r.state, &r.outcome, &r.removeState, &r.removedBy, &r.due); err != nil {
		t.Fatal(err)
	}
	return r
}

// A crash at each point between the add's answer and its settlement never
// deletes an item a committed record does not prove is the add's own, and
// never sends a second delete: a start inside the window finishes only a
// removal the settlement armed and no delete has started for.
func TestRemovalCrashRows(t *testing.T) {
	for _, tc := range []struct {
		name     string
		deferred bool
		drops    []string
		before   int    // deletes before the crash
		row      string // remove_state after the crash
		after    int    // deletes after the restart
	}{
		// Answer, then crash before the ack is recorded: no committed
		// record, so the rule keeps the item, before and after.
		{name: "answer, no record", drops: []string{"ack", "settle"}},
		{name: "answer, no record, deferred", deferred: true, drops: []string{"ack", "settle"}},
		// Record committed inline, delete sent, crash before the
		// settlement: nothing armed, nothing sent again.
		{name: "delete, no settlement", drops: []string{"settle", "removed"}, before: 1},
		// Record committed after the decision, settlement armed the
		// cleanup, crash before the delete's own record: the start sends
		// the one delete the crash left out.
		{name: "record, no delete", deferred: true, drops: []string{"removing", "removed"}, row: removeDue, after: 1},
		// The delete's record committed and the delete left, crash before
		// it was recorded as done: never sent again.
		{name: "delete started, not recorded", deferred: true, drops: []string{"removed"}, before: 1, row: removeStarting},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := store.OpenTest(t)
			f := &fakeRD{cached: false}
			srv := httptest.NewServer(f.handler(t))
			defer srv.Close()
			firstRun(t, startRun(t, db, f, srv.URL, claimTestNow, nil), tc.deferred, tc.drops...)
			if len(f.deleted) != tc.before {
				t.Fatalf("deleted %v before the crash, want %d", f.deleted, tc.before)
			}
			if r := readCrashRow(t, db); r.removeState != tc.row {
				t.Fatalf("after the crash %+v, want remove_state %q", r, tc.row)
			}
			// Two starts, one after the other: at most one delete in all.
			for range 2 {
				svc := startRun(t, db, f, srv.URL, claimTestNow.Add(5*time.Second), nil)
				flushClaims(t, svc.claims)
				svc.Close()
			}
			if len(f.deleted) != tc.before+tc.after {
				t.Fatalf("deleted %v after the restarts, want %d", f.deleted, tc.before+tc.after)
			}
			if r := readCrashRow(t, db); tc.after == 1 && (r.removedBy != string(reasonUncachedTrial) || r.due != 0) {
				t.Fatalf("finished removal not recorded: %+v", r)
			}
		})
	}
}

// The armed cleanup is finished only by a start of the same node of this
// installation, inside the window, while nothing else uses the item.
func TestRemovalCrashRestartScope(t *testing.T) {
	for _, tc := range []struct {
		name  string
		edit  func(t *testing.T, db *sql.DB, now *time.Time, node *string)
		after int
	}{
		{name: "same node, in the window", after: 1},
		{name: "window passed", edit: func(_ *testing.T, _ *sql.DB, now *time.Time, _ *string) {
			*now = claimTestNow.Add(claimCleanupWindow + time.Second)
		}},
		{name: "another node", edit: func(_ *testing.T, _ *sql.DB, _ *time.Time, node *string) { *node = "two" }},
		{name: "another installation", edit: func(t *testing.T, db *sql.DB, _ *time.Time, _ *string) {
			if _, err := db.Exec(`UPDATE debrid_claims SET install_id='other'`); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "item named by another claim", edit: func(t *testing.T, db *sql.DB, _ *time.Time, _ *string) {
			if _, err := db.Exec(`INSERT INTO debrid_claims (claim_id, provider_id, provider_kind, account_fp, info_hash, install_id, purpose, state, sent_at, item_id)
SELECT 'reuse', provider_id, provider_kind, account_fp, 'other', install_id, purpose, 'acked', sent_at+1, item_id FROM debrid_claims`); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "hash added again", edit: func(t *testing.T, db *sql.DB, _ *time.Time, _ *string) {
			if _, err := db.Exec(`INSERT INTO debrid_claims (claim_id, provider_id, provider_kind, account_fp, info_hash, install_id, purpose, state, sent_at)
SELECT 'again', provider_id, provider_kind, account_fp, info_hash, install_id, purpose, 'sent', sent_at+1 FROM debrid_claims`); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "legacy row armed on its ack", edit: func(t *testing.T, db *sql.DB, _ *time.Time, _ *string) {
			if _, err := db.Exec(`UPDATE debrid_claims SET remove_state=''`); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "removal switched off", edit: nil, after: -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := store.OpenTest(t)
			f := &fakeRD{cached: false}
			srv := httptest.NewServer(f.handler(t))
			defer srv.Close()
			hub := clusterbus.NewHub()
			firstRun(t, startRun(t, db, f, srv.URL, claimTestNow, hub.Node("one")), true, "removing", "removed")
			if len(f.deleted) != 0 {
				t.Fatalf("deleted %v before the crash", f.deleted)
			}
			now, node := claimTestNow.Add(5*time.Second), "one"
			if tc.edit != nil {
				tc.edit(t, db, &now, &node)
			}
			svc := startRunOff(t, db, f, srv.URL, now, hub.Node(node), tc.after < 0)
			svc.SetCluster(nil)
			svc.Close()
			if want := max(tc.after, 0); len(f.deleted) != want {
				t.Fatalf("deleted %v after the restart, want %d", f.deleted, want)
			}
		})
	}
}

// startRunOff is startRun with removal optionally switched off.
func startRunOff(t *testing.T, db *sql.DB, f *fakeRD, url string, now time.Time, node clusterbus.Node, off bool) *Service {
	t.Helper()
	if !off {
		return startRun(t, db, f, url, now, node)
	}
	cfg := config.Debrid{CachedOnly: true, Providers: []config.DebridProvider{{ID: "rd", Kind: config.DebridRealDebrid, APIKey: testKey, Enabled: true}}}
	svc := NewService(cfg, Options{DB: db, InstallID: claimTestInstall, Now: func() time.Time { return now },
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		NewProvider: func(_ config.DebridProvider, o ProviderOptions) (Provider, error) {
			o.BaseURL = url
			return newRealDebrid(testKey, o), nil
		}})
	if node != nil {
		svc.SetCluster(node)
	}
	svc.cleanups.Wait()
	return svc
}

// Two starts take up the same armed row at once (a run that overlaps the
// next): the record that a delete may leave changes the row for one of
// them only, so one delete leaves.
func TestRemovalCrashConcurrentStarts(t *testing.T) {
	db := store.OpenTest(t)
	f := &fakeRD{cached: false}
	srv := httptest.NewServer(f.handler(t))
	defer srv.Close()
	firstRun(t, startRun(t, db, f, srv.URL, claimTestNow, nil), true, "removing", "removed")
	arm := func(state string) {
		if _, err := db.Exec(`UPDATE debrid_claims SET remove_state=?`, state); err != nil {
			t.Fatal(err)
		}
	}
	arm("") // both starts pass over it, then it is armed again
	a := startRun(t, db, f, srv.URL, claimTestNow.Add(time.Second), nil)
	b := startRun(t, db, f, srv.URL, claimTestNow.Add(time.Second), nil)
	arm(removeDue)
	// Each start's record waits until both have read the row armed.
	var arrived sync.WaitGroup
	arrived.Add(2)
	for _, s := range []*Service{a, b} {
		s.claims.beforeWrite = func(ctx context.Context) bool {
			if ctx.Value(claimOpKindKey{}) == "removing" {
				arrived.Done()
				arrived.Wait()
			}
			return true
		}
	}
	var wg sync.WaitGroup
	for _, s := range []*Service{a, b} {
		wg.Go(func() { c, _ := s.claimCleanup(""); s.finishClaimCleanup(t.Context(), c) })
	}
	wg.Wait()
	flushClaims(t, a.claims)
	flushClaims(t, b.claims)
	a.Close()
	b.Close()
	if len(f.deleted) != 1 {
		t.Fatalf("deleted %v, want exactly one delete", f.deleted)
	}
}
