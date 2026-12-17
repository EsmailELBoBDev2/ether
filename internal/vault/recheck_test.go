package vault

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

// recheckVerifier answers by each record's first article id and counts the
// checks; its answer per record can be changed between steps.
type recheckVerifier struct {
	mu         sync.Mutex
	answers    map[string]error // nil: whole; errMissing: missing; else uncertain
	during     func()
	checked    []string
	foreground int // checks not marked as background work
}

var errMissing = errors.New("missing")

func (v *recheckVerifier) VerifyArticles(ctx context.Context, ids []string, _ []string) (bool, error) {
	v.mu.Lock()
	if !core.IsBackgroundCheck(ctx) {
		v.foreground++
	}
	v.checked = append(v.checked, ids[0])
	err := v.answers[ids[0]]
	during := v.during
	v.mu.Unlock()
	if during != nil {
		during()
	}
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, errMissing):
		return false, nil
	}
	return false, err
}

func (v *recheckVerifier) seen() string {
	v.mu.Lock()
	defer v.mu.Unlock()
	return strings.Join(v.checked, " ")
}

type recheckRun struct {
	t      *testing.T
	lib    *library
	db     *sql.DB
	v      *recheckVerifier
	r      *Rechecker
	scope  string
	locked bool
	now    time.Time
	keys   map[string]Key
}

func newRecheckRun(t *testing.T) *recheckRun {
	t.Helper()
	run := &recheckRun{t: t, db: store.OpenTest(t), v: &recheckVerifier{answers: map[string]error{}}, scope: "S2",
		now: time.Unix(1_800_000_000, 0), keys: map[string]Key{}}
	lib, err := Open(t.Context(), Options{Dir: t.TempDir(), DB: run.db, Now: func() time.Time { return run.now }})
	if err != nil {
		t.Fatal(err)
	}
	run.lib = lib.(*library)
	run.lib.SetProviderScope(run.scope)
	run.r = NewRechecker(lib, run.v, func() (string, bool) { return run.scope, run.locked }, nil)
	run.r.now = func() time.Time { return run.now }
	t.Cleanup(run.r.Close)
	return run
}

func (run *recheckRun) setScope(scope string) {
	run.scope = scope
	run.lib.SetProviderScope(scope)
}

// add stores record name as Dead seen on scope, last used at lastUsed.
func (run *recheckRun) add(name, scope string, lastUsed int64) {
	run.t.Helper()
	nzb := fmt.Sprintf(`<nzb><file subject="%s.2020.1080p.mkv" poster="A"><groups><group>g</group></groups><segments><segment bytes="500" number="1">%s@x</segment></segments></file></nzb>`, name, name)
	k, err := run.lib.Put(run.t.Context(), PutRequest{NZB: []byte(nzb), Release: core.Release{IndexerID: "idx1", ID: name, Name: name + ".2020.1080p"}})
	if err != nil {
		run.t.Fatal(err)
	}
	run.keys[name] = k
	if _, err := run.db.ExecContext(run.t.Context(), `UPDATE vault_releases SET health=?,health_at=?,outcome_scope=?,last_used=? WHERE key=?`, HealthDead, run.now.Unix(), scope, lastUsed, k); err != nil {
		run.t.Fatal(err)
	}
}

// inKeyOrder lists the names' first article ids in the order of their keys,
// the order a walk visits them.
func (run *recheckRun) inKeyOrder(names ...string) string {
	sorted := append([]string(nil), names...)
	sort.Slice(sorted, func(i, j int) bool { return run.keys[sorted[i]] < run.keys[sorted[j]] })
	for i, n := range sorted {
		sorted[i] = n + "@x"
	}
	return strings.Join(sorted, " ")
}

func (run *recheckRun) state(name string) string {
	run.t.Helper()
	var h int
	var scope string
	if err := run.db.QueryRowContext(run.t.Context(), `SELECT health,outcome_scope FROM vault_releases WHERE key=?`, run.keys[name]).Scan(&h, &scope); err != nil {
		run.t.Fatal(err)
	}
	return fmt.Sprintf("%d/%s", h, scope)
}

// walk steps until the rechecker idles or asks to wait, and says which.
func (run *recheckRun) walk() string {
	run.t.Helper()
	for range 50 {
		wait, idle := run.r.step(run.t.Context())
		if idle {
			return "idle"
		}
		if wait > time.Hour/recheckPerHour {
			return "wait " + wait.Round(time.Minute).String()
		}
	}
	run.t.Fatal("the walk does not end")
	return ""
}

func (run *recheckRun) expect(step, got, want string) {
	run.t.Helper()
	if got != want {
		run.t.Fatalf("%s: got %q, want %q", step, got, want)
	}
}

var (
	deadOn   = func(scope string) string { return fmt.Sprintf("%d/%s", HealthDead, scope) }
	wholeNow = fmt.Sprintf("%d/", HealthOK)
)

// After the providers change, a Dead seen on the old ones is checked again
// from its stored bytes: whole clears it, missing ties it to the new
// providers, an uncertain answer leaves it and is tried again later.
func TestRecheckAfterAProviderChange(t *testing.T) {
	t.Run("whole on the new providers: cleared", func(t *testing.T) {
		run := newRecheckRun(t)
		run.add("a", "S1", 30)
		run.expect("walk", run.walk(), "idle")
		run.expect("after", run.state("a"), wholeNow)
		run.expect("foreground checks", fmt.Sprint(run.v.foreground), "0")
	})
	t.Run("missing on the new providers: dead on them", func(t *testing.T) {
		run := newRecheckRun(t)
		run.add("a", "S1", 30)
		run.v.answers["a@x"] = errMissing
		run.expect("walk", run.walk(), "idle")
		run.expect("after", run.state("a"), deadOn("S2"))
		run.expect("walk again", run.walk(), "idle")
		run.expect("checks", run.v.seen(), "a@x")
	})
	t.Run("check times out, then succeeds an hour later: playable", func(t *testing.T) {
		run := newRecheckRun(t)
		run.add("a", "S1", 30)
		run.v.answers["a@x"] = context.DeadlineExceeded
		run.expect("walk", run.walk(), "wait 1h0m0s")
		run.expect("after a timeout", run.state("a"), deadOn("S1"))
		run.now = run.now.Add(30 * time.Minute)
		run.expect("half an hour on", run.walk(), "wait 30m0s")
		run.v.answers["a@x"] = nil
		run.now = run.now.Add(30 * time.Minute)
		run.expect("an hour on", run.walk(), "idle")
		run.expect("after", run.state("a"), wholeNow)
		run.expect("checks", run.v.seen(), "a@x a@x")
	})
	t.Run("providers change during the check: dropped", func(t *testing.T) {
		run := newRecheckRun(t)
		run.add("a", "S1", 30)
		run.v.answers["a@x"] = errMissing
		run.v.during = func() { run.setScope("S3"); run.v.during = nil }
		run.r.step(t.Context())
		run.expect("after", run.state("a"), deadOn("S1"))
	})
	t.Run("a provider is locked out: no check", func(t *testing.T) {
		run := newRecheckRun(t)
		run.add("a", "S1", 30)
		run.locked = true
		run.expect("walk", run.walk(), "wait 1h0m0s")
		run.expect("after", run.state("a"), deadOn("S1"))
		run.expect("checks", run.v.seen(), "")
	})
}

// Only Dead records that do not speak for the current providers are
// checked, in key order; evicted, torrent and current ones not.
func TestRecheckPicksStaleRecordsOnly(t *testing.T) {
	run := newRecheckRun(t)
	run.add("none", "", 30)
	run.add("old", "S1", 40)
	run.add("oldplay", "p:S1", 20)
	run.add("current", "S2", 50)
	run.add("currentplay", "p:S2", 60)
	run.add("evicted", "", 70)
	if _, err := run.db.ExecContext(t.Context(), `UPDATE vault_releases SET dead=2 WHERE key=?`, run.keys["evicted"]); err != nil {
		t.Fatal(err)
	}
	run.add("good", "", 80)
	if _, err := run.db.ExecContext(t.Context(), `UPDATE vault_releases SET health=? WHERE key=?`, HealthOK, run.keys["good"]); err != nil {
		t.Fatal(err)
	}
	tk, err := run.lib.Put(t.Context(), TorrentRecord(core.Release{IndexerID: "idx1", ID: "t", Name: "T.2020", InfoHash: "0123456789abcdef0123456789abcdef01234567", Protocol: core.ProtocolTorrent}, nil, nil))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := run.db.ExecContext(t.Context(), `UPDATE vault_releases SET health=?,last_used=90 WHERE key=?`, HealthDead, tk); err != nil {
		t.Fatal(err)
	}
	run.expect("walk", run.walk(), "idle")
	run.expect("checks", run.v.seen(), run.inKeyOrder("old", "none", "oldplay"))
}

// One walk visits every stale record once, uncertain ones included, before
// any is tried again, and a new walk starts at most an hour after the last.
func TestRecheckWalksEveryRecordBeforeRetrying(t *testing.T) {
	run := newRecheckRun(t)
	run.add("a", "S1", 30)
	run.add("b", "S1", 20)
	run.add("c", "S1", 10)
	run.v.answers["a@x"] = errors.New("connection reset")
	run.v.answers["c@x"] = errMissing
	run.expect("first walk", run.walk(), "wait 1h0m0s")
	run.expect("checks", run.v.seen(), run.inKeyOrder("a", "b", "c"))
	run.expect("b", run.state("b"), wholeNow)
	run.expect("c", run.state("c"), deadOn("S2"))
	run.now = run.now.Add(time.Hour)
	run.expect("second walk", run.walk(), "wait 1h0m0s")
	run.expect("checks", run.v.seen(), run.inKeyOrder("a", "b", "c")+" a@x")
}

// countingStore counts the stale listings the walk makes.
type countingStore struct {
	*library
	lists atomic.Int32
}

func (c *countingStore) StaleDead(ctx context.Context, after Key, limit int) ([]Entry, error) {
	c.lists.Add(1)
	return c.library.StaleDead(ctx, after, limit)
}

// The loop starts on a kick, keeps to recheckPerHour checks an hour on its
// clock, goes idle when nothing is left (and lists nothing more), and walks
// again when the providers change.
func TestRecheckLoopPaceIdleAndProviderChange(t *testing.T) {
	run := newRecheckRun(t)
	names := []string{"r0", "r1", "r2"}
	for i, n := range names {
		run.add(n, "S1", int64(10+i))
		run.v.answers[n+"@x"] = errMissing
	}
	store := &countingStore{library: run.lib}
	r := NewRechecker(store, run.v, func() (string, bool) { return run.scope, run.locked }, nil)
	defer r.Close()
	var mu sync.Mutex
	clock := run.now
	var waits []time.Duration
	r.now = func() time.Time { mu.Lock(); defer mu.Unlock(); return clock }
	r.wait = func(ctx context.Context, d time.Duration) bool {
		mu.Lock()
		waits = append(waits, d)
		clock = clock.Add(d)
		mu.Unlock()
		return ctx.Err() == nil
	}
	idle := make(chan struct{}, 4)
	r.onIdle = func() { idle <- struct{}{} }
	awaitIdle := func(step string) {
		t.Helper()
		select {
		case <-idle:
		case <-time.After(10 * time.Second):
			t.Fatalf("%s: the walk did not go idle; checks %q", step, run.v.seen())
		}
	}
	r.Kick()
	awaitIdle("first walk")
	walk := run.inKeyOrder(names...)
	run.expect("first walk", run.v.seen(), walk)
	run.expect("lists", fmt.Sprint(store.lists.Load()), "4")
	for _, n := range names {
		run.expect(n, run.state(n), deadOn("S2"))
	}
	mu.Lock()
	for _, d := range waits {
		if d < time.Hour/recheckPerHour {
			t.Fatalf("checks closer than %v apart: %v", time.Hour/recheckPerHour, waits)
		}
	}
	mu.Unlock()
	run.expect("lists while idle", fmt.Sprint(store.lists.Load()), "4")
	run.setScope("S3")
	r.Kick()
	awaitIdle("after a provider change")
	run.expect("after a provider change", run.v.seen(), walk+" "+walk)
	run.expect("foreground checks", fmt.Sprint(run.v.foreground), "0")
}

// A record touched while the walk runs is still visited, once.
func TestRecheckVisitsATouchedRecordOnce(t *testing.T) {
	run := newRecheckRun(t)
	for i, n := range []string{"a", "b", "c", "d"} {
		run.add(n, "S1", int64(10+i))
	}
	first := strings.Fields(run.inKeyOrder("a", "b", "c", "d"))
	run.v.during = func() {
		run.v.during = nil
		for n, k := range run.keys {
			if n+"@x" == first[len(first)-1] {
				if _, err := run.db.ExecContext(t.Context(), `UPDATE vault_releases SET last_used=999 WHERE key=?`, k); err != nil {
					t.Error(err)
				}
			}
		}
	}
	run.expect("walk", run.walk(), "idle")
	run.expect("checks", run.v.seen(), strings.Join(first, " "))
}

// The newer Dead wins: a check that sampled a stale Dead does not clear one
// written while it ran, even in the same second.
func TestRecheckDoesNotClearANewerDead(t *testing.T) {
	run := newRecheckRun(t)
	run.add("a", "", 10)
	run.v.during = func() {
		if err := MarkPlaybackMissing(t.Context(), run.lib, run.keys["a"], run.scope, false); err != nil {
			t.Error(err)
		}
	}
	run.expect("walk", run.walk(), "idle")
	run.expect("after", run.state("a"), deadOn("p:S2"))
}

// A lockout that begins during a check drops its result.
func TestRecheckDropsAResultWhenALockoutBegins(t *testing.T) {
	run := newRecheckRun(t)
	run.add("a", "S1", 10)
	run.v.answers["a@x"] = errMissing
	run.v.during = func() { run.locked = true }
	run.expect("walk", run.walk(), "wait 1h0m0s")
	run.expect("after", run.state("a"), deadOn("S1"))
}

// The listing walks the primary key: no sort, whatever the table holds.
func TestStaleListingNeedsNoSort(t *testing.T) {
	run := newRecheckRun(t)
	ctx := t.Context()
	conn, err := run.db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	explain := "EXPLAIN QUERY PLAN "
	if store.DialectOf(run.db) == store.Postgres {
		explain = "EXPLAIN "
		if _, err := conn.ExecContext(ctx, `SET enable_seqscan=off`); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := conn.QueryContext(ctx, explain+staleDeadSQL, run.lib.staleArgs("nzb:0", 1)...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	cols, _ := rows.Columns()
	var plan []string
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, fmt.Sprint(vals...))
	}
	text := strings.Join(plan, "\n")
	if strings.Contains(text, "TEMP B-TREE") || strings.Contains(text, "Sort") {
		t.Fatalf("the listing sorts:\n%s", text)
	}
	if !strings.Contains(text, "INDEX") && !strings.Contains(text, "Index") {
		t.Fatalf("the listing does not walk the key index:\n%s", text)
	}
}

// addPlugin stores a plugin document as Dead seen on scope.
func (run *recheckRun) addPlugin(name, scope string) {
	run.t.Helper()
	nzb := fmt.Sprintf(`<nzb><file subject="%s.2020.1080p.mkv" poster="A"><groups><group>g</group></groups><segments><segment bytes="500" number="1">%s@x</segment></segments></file></nzb>`, name, name)
	k, err := run.lib.Put(run.t.Context(), PutRequest{NZB: []byte(nzb), PluginNZBID: "doc-" + name,
		Release: core.Release{IndexerID: "addon", ID: name, Name: name + ".2020.1080p"}})
	if err != nil {
		run.t.Fatal(err)
	}
	if !strings.HasPrefix(string(k), pluginNZBKeyPrefix) {
		run.t.Fatalf("plugin document stored under %q", k)
	}
	run.keys[name] = k
	if _, err := run.db.ExecContext(run.t.Context(), `UPDATE vault_releases SET health=?,health_at=?,outcome_scope=? WHERE key=?`, HealthDead, run.now.Unix(), scope, k); err != nil {
		run.t.Fatal(err)
	}
}

// A plugin document is checked like any record: from its own stored bytes
// (the walk has no way to fetch), within the same recheckPerHour pace.
func TestRecheckChecksPluginDocumentsFromStoredBytesAtTheSamePace(t *testing.T) {
	run := newRecheckRun(t)
	run.addPlugin("plug", "S1")
	run.add("idx", "S1", 10)
	run.v.answers["idx@x"] = errMissing
	r := run.r
	var waits []time.Duration
	clock := run.now
	var mu sync.Mutex
	r.now = func() time.Time { mu.Lock(); defer mu.Unlock(); return clock }
	r.wait = func(ctx context.Context, d time.Duration) bool {
		mu.Lock()
		waits = append(waits, d)
		clock = clock.Add(d)
		mu.Unlock()
		return ctx.Err() == nil
	}
	idle := make(chan struct{}, 1)
	r.onIdle = func() { idle <- struct{}{} }
	r.Kick()
	select {
	case <-idle:
	case <-time.After(10 * time.Second):
		t.Fatalf("the walk did not go idle; checks %q", run.v.seen())
	}
	run.expect("checks", run.v.seen(), run.inKeyOrder("plug", "idx"))
	run.expect("plugin document", run.state("plug"), wholeNow)
	run.expect("indexer record", run.state("idx"), deadOn("S2"))
	mu.Lock()
	defer mu.Unlock()
	if len(waits) != 2 {
		t.Fatalf("waits %v, want one pause after each check", waits)
	}
	for _, d := range waits {
		if d < time.Hour/recheckPerHour {
			t.Fatalf("checks closer than %v apart: %v", time.Hour/recheckPerHour, waits)
		}
	}
}
