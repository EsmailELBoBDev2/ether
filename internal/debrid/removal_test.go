package debrid

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/store"
)

// A provider method value may only be passed straight to a routing helper.
// This includes the plugin bridge and the separate TorBox queue operation.
func TestProviderRemovalRouting(t *testing.T) {
	fs := token.NewFileSet()
	for _, dir := range []string{".", "../plugins/adapters"} {
		files, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil {
			t.Fatal(err)
		}
		for _, path := range files {
			if strings.HasSuffix(path, "_test.go") {
				continue
			}
			file, err := parser.ParseFile(fs, path, nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			ast.PreorderStack(file, nil, func(n ast.Node, stack []ast.Node) bool {
				if len(stack) < 2 {
					return true
				}
				decl, _ := stack[1].(*ast.FuncDecl)
				name := ""
				if decl != nil {
					name = decl.Name.Name
				}
				if removalWireOperation(n, stack[len(stack)-1]) && name != "Remove" && name != "removeQueued" && name != "endpointClass" {
					t.Errorf("%s: raw provider removal outside adapter", fs.Position(n.Pos()))
				}
				switch x := n.(type) {
				case *ast.SelectorExpr:
					if x.Sel.Name != "Remove" && x.Sel.Name != "removeQueued" {
						return true
					}
					call, ok := stack[len(stack)-1].(*ast.CallExpr)
					if ok && call.Fun == x && len(call.Args) == 1 { // local LRU caches
						if field, ok := x.X.(*ast.SelectorExpr); ok && (field.Sel.Name == "history" || field.Sel.Name == "removedTrials") {
							return true
						}
					}
					if ok && len(call.Args) > 0 && call.Args[len(call.Args)-1] == x {
						if fn, ok := call.Fun.(*ast.SelectorExpr); ok && slices.Contains([]string{"cleanupAdded", "RemoveAdded", "removeTrial"}, fn.Sel.Name) {
							return true
						}
						if fn, ok := call.Fun.(*ast.Ident); ok && fn.Name == "removeProviderItem" {
							return true
						}
					}
					t.Errorf("%s: removal outside gate", fs.Position(x.Pos()))
				case *ast.CallExpr:
					if fn, ok := x.Fun.(*ast.Ident); ok && fn.Name == "remove" && len(x.Args) == 2 {
						if name != "removeProviderItem" {
							t.Errorf("%s: direct removal callback", fs.Position(x.Pos()))
						}
					}
				}
				return true
			})
		}
	}
}

// Check both HTTP deletes and the adapters that delete by POST or RPC.
func removalWireOperation(n, parent ast.Node) bool {
	switch x := n.(type) {
	case *ast.SelectorExpr:
		return x.Sel.Name == "MethodDelete"
	case *ast.BasicLit:
		switch x.Value {
		case `"DELETE"`, `"/v4/magnet/delete"`, `"/cloud/remove"`, `"/queued/controlqueued"`, `"/torrents/controltorrent"`:
			_, field := parent.(*ast.KeyValueExpr)
			return field
		case `"delete"`:
			_, operation := parent.(*ast.KeyValueExpr)
			return operation
		case `"remove"`:
			_, call := parent.(*ast.CallExpr)
			return call
		}
	}
	return false
}

func TestRemovalDecisions(t *testing.T) {
	db := store.OpenTest(t)
	ctx := t.Context()
	for _, tc := range []struct {
		kind          string
		reason        claimReason
		origin, proof string
		today, shadow bool
		veto          string
	}{
		{config.DebridRealDebrid, reasonUncachedTrial, originCreated, proofStrong, true, true, ""},
		{config.DebridAllDebrid, reasonUncachedTrial, originCreated, proofPartial, true, true, ""},
		{config.DebridTorBox, reasonUncachedTrial, originCreated, proofPartial, true, true, ""},
		{config.DebridTorrin, reasonUncachedTrial, "", "", true, false, ""},
		{config.DebridDebridLink, reasonUncachedTrial, originUnknown, proofNone, true, false, ""},
		{config.DebridOffcloud, reasonUncachedTrial, originUnknown, proofNone, true, false, ""},
		{"plugin:example", reasonUncachedTrial, originUnknown, proofNone, true, false, ""},
		{config.DebridTorBox, reasonQueuedTrial, originUnknown, proofPartial, true, false, ""},
		{config.DebridRealDebrid, reasonFailedTrial, originCreated, proofStrong, true, false, ""},
		{config.DebridRealDebrid, reasonBlockedLink, "", "", true, false, ""},
		{config.DebridRealDebrid, reasonReadyLoser, "", "", true, false, ""},
		{config.DebridRealDebrid, reasonUncachedTrial, originCreated, proofStrong, false, false, vetoConfig},
		{config.DebridTorBox, reasonQueuedTrial, originUnknown, proofPartial, false, false, vetoInUse},
		{config.DebridRealDebrid, reasonBlockedLink, "", "", false, false, vetoInUse},
	} {
		t.Run(tc.kind+"/"+string(tc.reason)+tc.veto, func(t *testing.T) {
			scope := claimTestScope(db, tc.kind, true)
			var a *claimAttempt
			if tc.origin != "" {
				a = scope.begin()
				a.send(ctx)
				ans := claimAnswer{itemID: "T1", itemKind: itemTorrent, origin: tc.origin, proof: tc.proof}
				if strings.HasPrefix(tc.kind, "plugin:") {
					ans.itemKind = itemPlugin
				}
				if tc.reason == reasonQueuedTrial {
					ans.itemID, ans.altID, ans.itemKind = "", "T1", itemQueued
				}
				a.ack(ans)
				flushClaims(t, scope.w)
			}
			match := func(k ClaimShadowKey) bool {
				return k.Kind == shadowKind(tc.kind) && k.Reason == string(tc.reason) && k.Veto == tc.veto && k.Would() == tc.shadow && (k.Today == todayRemoved) == tc.today
			}
			before := shadowCountWhere(match)
			calls := 0
			remove := func(context.Context, string) error { calls++; return nil }
			req := AcquireRequest{claims: scope, RemoveUncached: tc.veto != vetoConfig, MayRemove: func(context.Context, string) bool {
				if tc.veto == vetoConfig {
					t.Fatal("checked active use with removal disabled")
				}
				return tc.veto != vetoInUse
			}}
			switch tc.reason {
			case reasonReadyLoser, reasonBlockedLink:
				f := &fakeRD{}
				srv := httptest.NewServer(f.handler(t))
				defer srv.Close()
				svc := rdService(t, srv.URL)
				e := svc.active()[0]
				if tc.reason == reasonBlockedLink {
					svc.blockedFile(ctx, e, testHash, "T1", true, req.MayRemove)
				} else {
					(&playTrial{svc: svc, entry: e, p: Payload{Provider: "rd", TorrentID: "T1", InfoHash: testHash}}).finish(ctx, Payload{})
				}
				calls = len(f.deleted)
			case reasonQueuedTrial:
				req.removeTrial(ctx, a, tc.reason, "T1", req.mayRemove, remove)
			default:
				if strings.HasPrefix(tc.kind, "plugin:") {
					req.RemoveAdded(ctx, &AddClaim{a: a}, "T1", remove)
				} else {
					req.cleanupAdded(ctx, tc.reason, true, "T1", remove)
				}
			}
			if calls != boolInt(tc.today) || shadowCountWhere(match)-before != 1 {
				t.Errorf("deletes %d, want today %v, shadow %v; counts %v", calls, tc.today, tc.shadow, ClaimShadowCounts())
			}
			flushClaims(t, scope.w)
		})
	}
}

// Exercise all combinations of recorded add sequences, inline vetoes and
// subsequent trial dispositions. The request lists are from before routing.
func TestRemovalSequences(t *testing.T) {
	ctx := t.Context()
	for _, tc := range baseCases() {
		t.Run(tc.name, func(t *testing.T) {
			for _, enabled := range []bool{false, true} {
				for _, allowed := range []bool{false, true} {
					scope := claimTestScope(nil, strings.Split(tc.name, "/")[0], true)
					got, acq, err := runBase(t, tc, ctx, func(r *AcquireRequest) {
						r.claims = scope
						r.RemoveUncached = enabled
						r.MayRemove = func(context.Context, string) bool { return allowed }
					})
					scope.settle(acq, err)
					want := tc.requests
					if !enabled || !allowed {
						switch want[len(want)-1] {
						case "POST /v4/magnet/delete id=555", "DELETE /torrents/delete/T1", "POST /cloud/remove", "POST /queued/controlqueued":
							want = want[:len(want)-1]
						}
					}
					if acq != nil && tc.name == config.DebridRealDebrid {
						var log requestLog
						srv := httptest.NewServer(log.wrap((&fakeRD{}).handler(t)))
						defer srv.Close()
						svc := rdService(t, srv.URL)
						e := svc.active()[0]
						p := Payload{Provider: "rd", TorrentID: acq.TorrentID, InfoHash: testHash}
						trial := playTrial{svc: svc, entry: e, p: p, reused: !allowed}
						var winner Payload
						if !enabled {
							winner = p
						}
						trial.finish(ctx, winner)
						got = append(got, log.snapshot()...)
						if enabled && allowed {
							want = append(slices.Clone(want), "DELETE /torrents/delete/T1")
						}
					}
					if !slices.Equal(got, want) {
						t.Errorf("enabled %v allowed %v: %q, want %q", enabled, allowed, got, want)
					}
				}
			}
		})
	}
}

// Sharing discovered after the add changes only the shadow. The existing
// active-use veto still decides whether the request goes out.
func TestRemovalSharedTrial(t *testing.T) {
	db := store.OpenTest(t)
	ctx := t.Context()
	svc := &Service{playTrials: map[leaseKey]*playTrial{}}
	scope := claimTestScope(db, config.DebridRealDebrid, true)
	scope.svc = svc
	svc.playTrials[leaseKey{scope.providerID, "T1"}] = &playTrial{reused: true}
	a := scope.begin()
	a.send(ctx)
	a.ack(claimAnswer{itemID: "T1", itemKind: itemTorrent, origin: originCreated, proof: proofStrong})
	flushClaims(t, scope.w)
	key := ClaimShadowKey{Kind: scope.kind, Reason: string(reasonUncachedTrial), Why: "sharing possible", Committed: true, Today: todayRemoved}
	before := shadowCount(key)
	r := AcquireRequest{claims: scope, RemoveUncached: true}
	if !r.cleanupAdded(ctx, reasonUncachedTrial, true, "T1", func(context.Context, string) error { return nil }) || shadowCount(key)-before != 1 {
		t.Fatal("expected a delete today and a shared item retained in shadow")
	}
	flushClaims(t, scope.w)
}

func TestRemovalProofAtDecision(t *testing.T) {
	scope := claimTestScope(store.OpenTest(t), config.DebridTorBox, true)
	a := scope.begin()
	a.send(t.Context())
	a.ack(claimAnswer{itemID: "T1", itemKind: itemTorrent})
	flushClaims(t, scope.w)
	release := stallWriter(t, scope.w)
	a.prove(originCreated, proofPartial, nil)
	check := func(id string, age time.Duration, want bool) {
		t.Helper()
		scope.now = func() time.Time { return claimTestNow.Add(age) }
		snap := snapshotRemoval(t.Context(), a, reasonUncachedTrial, id)
		got, why := snap.key.Policy, snap.key.Why
		if !snap.key.Committed || got != want {
			t.Errorf("id %s age %v: %v (%s), want %v", id, age, got, why, want)
		}
	}
	check("T1", 0, false)
	release()
	flushClaims(t, scope.w)
	check("other", 0, false)
	check("T1", -time.Second, false)
	check("T1", 30*time.Second, true)
	check("T1", 30*time.Second+time.Nanosecond, false)
}

func TestRemovalReporting(t *testing.T) {
	ctx := t.Context()
	remove := func(context.Context, string) error { return nil }
	r := AcquireRequest{RemoveUncached: true}
	unknown := func(k ClaimShadowKey) bool { return k.Kind == "unknown" }
	before := shadowCountWhere(unknown)
	if !r.cleanupAdded(ctx, reasonUncachedTrial, true, "T1", remove) || shadowCountWhere(unknown) != before {
		t.Error("unscoped cleanup should delete without reporting")
	}

	scope := claimTestScope(store.OpenTest(t), config.DebridRealDebrid, true)
	r.claims = scope
	a := scope.begin()
	a.send(ctx)
	a.ack(claimAnswer{itemID: "T1", itemKind: itemTorrent, origin: originCreated, proof: proofStrong})
	flushClaims(t, scope.w)
	match := func(k ClaimShadowKey) bool {
		return k.Kind == scope.kind && k.Reason == string(reasonUncachedTrial) && k.Today == todayRemoved
	}
	before = shadowCountWhere(match)
	scope.w.onEnqueue = func() {
		if shadowCountWhere(match) != before {
			t.Error("reported before queuing the removal")
		}
	}
	if !r.cleanupAdded(ctx, reasonUncachedTrial, true, "T1", remove) || shadowCountWhere(match) != before+1 {
		t.Error("missing removal report")
	}
	scope.w.onEnqueue = nil
	flushClaims(t, scope.w)
}
