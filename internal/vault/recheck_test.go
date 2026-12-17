package vault

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

// recheckVerifier answers by each record's first article id and counts the
// checks; its answer per record can be changed between steps.
type recheckVerifier struct {
	mu      sync.Mutex
	answers map[string]error // nil: whole; errMissing: missing; else uncertain
	during  func()
	checked []string
}

var errMissing = errors.New("missing")

func (v *recheckVerifier) VerifyArticles(_ context.Context, ids []string, _ []string) (bool, error) {
	v.mu.Lock()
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
	lib, err := Open(t.Context(), Options{Dir: t.TempDir(), DB: run.db})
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
	if _, err := run.db.ExecContext(run.t.Context(), `UPDATE vault_releases SET health=?,health_at=5,outcome_scope=?,last_used=? WHERE key=?`, HealthDead, scope, lastUsed, k); err != nil {
		run.t.Fatal(err)
	}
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
// checked, most recently used first; evicted, torrent and current ones not.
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
	run.expect("checks", run.v.seen(), "old@x none@x oldplay@x")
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
	run.expect("checks", run.v.seen(), "a@x b@x c@x")
	run.expect("b", run.state("b"), wholeNow)
	run.expect("c", run.state("c"), deadOn("S2"))
	run.now = run.now.Add(time.Hour)
	run.expect("second walk", run.walk(), "wait 1h0m0s")
	run.expect("checks", run.v.seen(), "a@x b@x c@x a@x")
}

// The loop starts on a kick, keeps to recheckPerHour checks an hour, and
// stops when nothing is left.
func TestRecheckLoopPaceAndStop(t *testing.T) {
	run := newRecheckRun(t)
	for i := range 3 {
		run.add(fmt.Sprintf("r%d", i), "S1", int64(10+i))
	}
	var mu sync.Mutex
	var waits []time.Duration
	run.r.wait = func(ctx context.Context, d time.Duration) bool {
		mu.Lock()
		waits = append(waits, d)
		mu.Unlock()
		return ctx.Err() == nil
	}
	run.expect("before a kick", run.v.seen(), "")
	run.r.Kick()
	deadline := time.Now().Add(5 * time.Second)
	for run.v.seen() != "r2@x r1@x r0@x" {
		if time.Now().After(deadline) {
			t.Fatalf("checks %q", run.v.seen())
		}
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond)
	run.r.Close()
	mu.Lock()
	defer mu.Unlock()
	if len(waits) < 2 {
		t.Fatalf("waits %v", waits)
	}
	for _, d := range waits {
		if d < time.Hour/recheckPerHour {
			t.Fatalf("checks closer than %v apart: %v", time.Hour/recheckPerHour, waits)
		}
	}
	run.expect("after it stopped", run.v.seen(), "r2@x r1@x r0@x")
}
