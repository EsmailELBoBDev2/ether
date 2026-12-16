package debrid

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

// The removal rule as one table. A provider item is deleted automatically
// only when it is this installation's own just-failed uncached trial add,
// the claim's ack named exactly that item with created proof the provider
// class can give, the ack (and any later proof) committed and changed its
// row, nothing shares or protects the item, removal of uncached adds is on,
// and the decision falls within the window after the answer. Every other
// row retains. Each row changes one condition of the base row; deletes
// are counted after the claim writer and any finished decision drained.

// ruleEnv is one row's acquisition: a claim scope with one answered add.
type ruleEnv struct {
	t       *testing.T
	scope   *claimScope
	a       *claimAttempt
	req     AcquireRequest
	ctx     context.Context
	reason  claimReason
	id      string
	route   string // "inline" (cleanupAdded), "trial" (removeTrial), "plugin", "loser", "blocked"
	ans     claimAnswer
	prove   bool             // TorBox: a later list read proves creation
	before  func(e *ruleEnv) // before the add is answered
	after   func(e *ruleEnv) // after the claim drained, before the decision
	pending func(e *ruleEnv) func()
	// keepWait: the decision may wait for the queued claim, which is
	// released while it waits; otherwise it must return with the claim
	// writer still stalled.
	keepWait bool
	atReturn int32 // deletes when the decision returned
	deletes  atomic.Int32
}

func ruleAnswer(kind string) (claimAnswer, bool) {
	switch kind {
	case config.DebridRealDebrid, config.DebridTorrin:
		return claimAnswer{itemID: "T1", itemKind: itemTorrent, origin: originCreated, proof: proofStrong}, false
	case config.DebridAllDebrid:
		return claimAnswer{itemID: "T1", itemKind: itemTorrent, origin: originCreated, proof: proofPartial, noDate: true}, false
	case config.DebridTorBox:
		return claimAnswer{itemID: "T1", itemKind: itemTorrent}, true
	case config.DebridPremiumize:
		return claimAnswer{itemKind: itemTransfer, altID: "T1"}, false
	case config.DebridDebridge:
		return claimAnswer{itemID: "T1", itemKind: itemStream}, false
	}
	if strings.HasPrefix(kind, "plugin:") {
		return claimAnswer{itemID: "T1", itemKind: itemPlugin, evidence: map[string]string{"added": "true"}}, false
	}
	return claimAnswer{itemID: "T1", itemKind: itemTorrent}, false
}

func runRuleRow(t *testing.T, kind string, change func(*ruleEnv)) int {
	t.Helper()
	n, _ := runRuleRowAt(t, kind, change)
	return n
}

// runRuleRowAt also reports the deletes made before the decision returned.
func runRuleRowAt(t *testing.T, kind string, change func(*ruleEnv)) (int, int) {
	t.Helper()
	db := store.OpenTest(t)
	e := &ruleEnv{t: t, ctx: context.Background(), reason: reasonUncachedTrial, id: "T1", route: "inline"}
	e.scope = claimTestScope(db, kind, true)
	e.ans, e.prove = ruleAnswer(kind)
	if strings.HasPrefix(kind, "plugin:") {
		e.route = "plugin"
	}
	e.req = AcquireRequest{claims: e.scope, RemoveUncached: true}
	if change != nil {
		change(e)
	}
	e.a = e.scope.begin()
	e.a.send(e.ctx)
	flushClaims(t, e.scope.w)
	if e.before != nil {
		e.before(e)
	}
	var release func()
	if e.pending != nil {
		release = e.pending(e)
	}
	e.a.ack(e.ans)
	if e.prove {
		e.a.prove(originCreated, proofPartial, map[string]string{"created_at": "x"})
	}
	if release == nil {
		flushClaims(t, e.scope.w)
	}
	if e.after != nil {
		e.after(e)
	}
	remove := func(context.Context, string) error { e.deletes.Add(1); return nil }
	decide := func() {
		switch e.route {
		case "inline":
			e.req.cleanupAdded(e.ctx, e.reason, true, e.id, remove)
		case "trial":
			e.req.removeTrial(e.ctx, e.a, e.reason, e.id, e.req.mayRemove, remove)
		case "plugin":
			e.req.RemoveAdded(e.ctx, &AddClaim{a: e.a}, e.id, remove)
		}
	}
	if release == nil {
		decide()
		e.atReturn = e.deletes.Load()
	} else {
		returned := make(chan struct{})
		go func() { decide(); e.atReturn = e.deletes.Load(); close(returned) }()
		if e.keepWait {
			time.Sleep(20 * time.Millisecond) // the order does not change the result: the wait is long
			release()
			<-returned
		} else {
			waitFor(t, "the decision returns while its claim is queued", func() bool {
				select {
				case <-returned:
					return true
				default:
					return false
				}
			})
			release()
		}
	}
	e.scope.settle(nil, core.ErrNotCached)
	settleRemovals(t, e.scope)
	return int(e.deletes.Load()), int(e.atReturn)
}

// ruleRows changes one condition of the base row each.
var ruleRows = []struct {
	name   string
	change func(*ruleEnv)
	want   int
}{
	{"base: own proven uncached trial", nil, 1},
	{"failed trial (dead or failed file choice)", func(e *ruleEnv) { e.reason = reasonFailedTrial }, 0},
	{"no claim for the item", func(e *ruleEnv) { e.id = "T9" }, 0},
	{"no claim record at all", func(e *ruleEnv) { e.req.claims = nil }, 0},
	{"different item than the claim named", func(e *ruleEnv) { e.route, e.id = "trial", "T2" }, 0},
	{"another installation", func(e *ruleEnv) { e.scope.installID = "" }, 0},
	{"reused item", func(e *ruleEnv) { e.ans.origin, e.ans.proof, e.prove = originReused, proofWeak, false }, 0},
	{"reconciled item", func(e *ruleEnv) { e.ans.origin, e.ans.proof, e.prove = originReconciled, proofWeak, false }, 0},
	{"origin unknown", func(e *ruleEnv) { e.ans.origin, e.ans.proof, e.prove = originUnknown, proofNone, false }, 0},
	{"created, with proof too weak for its class", func(e *ruleEnv) {
		e.ans.origin, e.ans.proof, e.prove = originCreated, proofWeak, false
	}, 0},
	{"origin unknown, with the proof its class accepts", func(e *ruleEnv) {
		e.ans.origin, e.prove = originUnknown, false
		if e.ans.proof == "" {
			e.ans.proof = proofPartial
		}
	}, 0},
	{"download, not a trial", func(e *ruleEnv) { e.scope.purpose = purposeDownload }, 0},
	{"not cached-only", func(e *ruleEnv) { e.scope.cachedOnly = false }, 0},
	{"shared: parallel acquisition", func(e *ruleEnv) {
		p := &accountPacer{acquiring: map[string]*hashOwner{}}
		o := &hashOwner{p: p, hash: testHash, parallel: 2}
		p.acquiring[testHash] = o
		e.ctx = context.WithValue(e.ctx, hashOwnerKey{}, o)
	}, 0},
	{"shared: superseded acquisition", func(e *ruleEnv) {
		p := &accountPacer{acquiring: map[string]*hashOwner{}}
		o := &hashOwner{p: p, hash: testHash, parallel: 1}
		p.acquiring[testHash] = &hashOwner{p: p, hash: testHash}
		e.ctx = context.WithValue(e.ctx, hashOwnerKey{}, o)
	}, 0},
	{"shared: unknown (pacer busy)", func(e *ruleEnv) {
		p := &accountPacer{acquiring: map[string]*hashOwner{}}
		o := &hashOwner{p: p, hash: testHash, parallel: 1}
		p.acquiring[testHash] = o
		e.ctx = context.WithValue(e.ctx, hashOwnerKey{}, o)
		e.after = func(*ruleEnv) { p.mu.Lock(); e.t.Cleanup(p.mu.Unlock) }
	}, 0},
	{"shared: another Play tracks it", func(e *ruleEnv) {
		e.scope.svc = &Service{playTrials: map[leaseKey]*playTrial{{e.scope.providerID, "T1"}: {}}}
	}, 0},
	{"ack lost", func(e *ruleEnv) {
		n := 0
		e.before = func(*ruleEnv) {
			e.scope.w.beforeWrite = func(context.Context) bool { n++; return n != 1 }
		}
	}, 0},
	{"ack changed no row", func(e *ruleEnv) {
		e.before = func(*ruleEnv) {
			n := 0
			e.scope.w.beforeWrite = func(context.Context) bool {
				if n++; n == 1 {
					_, _ = e.scope.w.db.Exec(`DELETE FROM debrid_claims`)
				}
				return true
			}
		}
	}, 0},
	{"answer in the future", func(e *ruleEnv) {
		e.after = func(*ruleEnv) { e.scope.now = func() time.Time { return claimTestNow.Add(-time.Second) } }
	}, 0},
	{"window edge (30 s)", func(e *ruleEnv) {
		e.after = func(*ruleEnv) { e.scope.now = func() time.Time { return claimTestNow.Add(claimCleanupWindow) } }
	}, 1},
	{"window passed", func(e *ruleEnv) {
		e.after = func(*ruleEnv) {
			e.scope.now = func() time.Time { return claimTestNow.Add(claimCleanupWindow + time.Millisecond) }
		}
	}, 0},
	{"removal of uncached adds off", func(e *ruleEnv) { e.req.RemoveUncached = false }, 0},
	{"in use (lease, pin or Play protection)", func(e *ruleEnv) {
		e.req.MayRemove = func(context.Context, string) bool { return false }
	}, 0},
	{"ack still queued (Play never waits)", func(e *ruleEnv) {
		e.pending = func(*ruleEnv) func() { return stallWriter(e.t, e.scope.w) }
	}, 1},
	{"ack still queued, then lost", func(e *ruleEnv) {
		e.pending = func(*ruleEnv) func() {
			entered, release := make(chan struct{}), make(chan struct{})
			n := 0
			e.scope.w.beforeWrite = func(context.Context) bool {
				n++
				if n == 1 {
					close(entered)
					<-release
				}
				return n != 2 // the ack
			}
			e.scope.w.write("test", `SELECT 1`)
			<-entered
			return func() { close(release) }
		}
	}, 0},
	{"ack still queued, Keep work", func(e *ruleEnv) {
		e.ctx = core.WithKeepAdd(e.ctx)
		e.pending = func(*ruleEnv) func() { return stallWriter(e.t, e.scope.w) }
	}, 1},
	{"ack still queued, Play carrying a Keep mark", func(e *ruleEnv) {
		e.ctx = core.WithExplicitPlay(core.WithKeepAdd(e.ctx))
		e.pending = func(*ruleEnv) func() { return stallWriter(e.t, e.scope.w) }
	}, 1},
}

// Play never waits for the claim: a removal decided while the ack is
// queued leaves only after it committed. Keep work alone waits a bounded
// time and then decides at once.
func TestRemovalRuleNeverWaitsOnPlay(t *testing.T) {
	old := keepClaimWait
	keepClaimWait = time.Hour
	t.Cleanup(func() { keepClaimWait = old })
	for _, tc := range []struct {
		name     string
		ctx      func(context.Context) context.Context
		keepWait bool
		atReturn int
	}{
		{"play", func(ctx context.Context) context.Context { return ctx }, false, 0},
		{"play carrying a Keep mark", func(ctx context.Context) context.Context { return core.WithExplicitPlay(core.WithKeepAdd(ctx)) }, false, 0},
		{"keep", core.WithKeepAdd, true, 1},
	} {
		for _, kind := range []string{config.DebridRealDebrid, config.DebridAllDebrid, config.DebridTorBox, config.DebridTorrin} {
			t.Run(kind+"/"+tc.name, func(t *testing.T) {
				total, atReturn := runRuleRowAt(t, kind, func(e *ruleEnv) {
					e.ctx = tc.ctx(e.ctx)
					e.keepWait = tc.keepWait
					e.pending = func(*ruleEnv) func() { return stallWriter(e.t, e.scope.w) }
				})
				if total != 1 || atReturn != tc.atReturn {
					t.Errorf("deletes %d (%d when the decision returned), want 1 (%d)", total, atReturn, tc.atReturn)
				}
			})
		}
	}
}

// The classes that can give created proof delete on the base row; the
// others never do.
var ruleClasses = []struct {
	kind    string
	deletes bool
}{
	{config.DebridRealDebrid, true},
	{config.DebridAllDebrid, true},
	{config.DebridTorBox, true},
	{config.DebridTorrin, true},
	{config.DebridDebridLink, false},
	{config.DebridOffcloud, false},
	{config.DebridPremiumize, false},
	{config.DebridDebridge, false},
	{"plugin:example", false},
}

func TestRemovalRule(t *testing.T) {
	for _, c := range ruleClasses {
		for _, row := range ruleRows {
			want := row.want
			if !c.deletes {
				want = 0
			}
			t.Run(c.kind+"/"+row.name, func(t *testing.T) {
				if got := runRuleRow(t, c.kind, row.change); got != want {
					t.Errorf("deletes %d, want %d", got, want)
				}
			})
		}
	}
}

// Reasons other than an uncached trial never delete, on any route.
func TestRemovalRuleReasons(t *testing.T) {
	for _, c := range ruleClasses {
		for _, tc := range []struct {
			name  string
			setup func(*ruleEnv)
		}{
			{"queued entry", func(e *ruleEnv) {
				e.route, e.reason = "trial", reasonQueuedTrial
				e.ans = claimAnswer{itemKind: itemQueued, altID: "T1", origin: originUnknown, proof: proofPartial}
				e.prove = false
			}},
			{"queued entry named created", func(e *ruleEnv) {
				e.route, e.reason = "trial", reasonUncachedTrial
				e.ans = claimAnswer{itemID: "T1", altID: "T1", itemKind: itemQueued, origin: originCreated, proof: proofStrong}
				e.prove = false
			}},
			{"blocked link", func(e *ruleEnv) { e.route, e.reason = "trial", reasonBlockedLink }},
			{"ready loser", func(e *ruleEnv) { e.route, e.reason = "trial", reasonReadyLoser }},
		} {
			t.Run(c.kind+"/"+tc.name, func(t *testing.T) {
				if got := runRuleRow(t, c.kind, tc.setup); got != 0 {
					t.Errorf("deletes %d, want 0", got)
				}
			})
		}
	}
}

// A creation proof written after the answer (TorBox's created_at) must
// commit before the delete: while it is queued the decision waits for it
// off Play's path, and a lost one keeps the item.
func TestRemovalRuleProofPending(t *testing.T) {
	for _, tc := range []struct {
		name           string
		stall, lose    bool
		want, atReturn int32
	}{
		{"proof committed", false, false, 1, 1},
		{"proof queued (Play never waits)", true, false, 1, 0},
		{"proof queued, then lost", true, true, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			scope := claimTestScope(store.OpenTest(t), config.DebridTorBox, true)
			a := scope.begin()
			a.send(ctx)
			a.ack(claimAnswer{itemID: "T1", itemKind: itemTorrent})
			flushClaims(t, scope.w)
			release := func() {}
			if tc.stall {
				hold, entered := make(chan struct{}), make(chan struct{})
				scope.w.beforeWrite = func(ctx context.Context) bool {
					switch ctx.Value(claimOpKindKey{}) {
					case "hold":
						close(entered)
						<-hold
					case "prove":
						return !tc.lose
					}
					return true
				}
				scope.w.write("hold", `SELECT 1`)
				<-entered
				release = func() { close(hold) }
			}
			a.prove(originCreated, proofPartial, map[string]string{"created_at": "x"})
			if !tc.stall {
				flushClaims(t, scope.w)
			}
			var deletes atomic.Int32
			req := AcquireRequest{claims: scope, RemoveUncached: true}
			req.cleanupAdded(ctx, reasonUncachedTrial, true, "T1", func(context.Context, string) error { deletes.Add(1); return nil })
			atReturn := deletes.Load()
			release()
			scope.settle(nil, core.ErrNotCached)
			settleRemovals(t, scope)
			if got := deletes.Load(); got != tc.want || atReturn != tc.atReturn {
				t.Fatalf("deletes %d (%d at return), want %d (%d)", got, atReturn, tc.want, tc.atReturn)
			}
		})
	}
}
