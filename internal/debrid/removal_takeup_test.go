package debrid

import (
	"context"
	"testing"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

// deletingKinds are the classes whose proven uncached trials the rule
// deletes.
var deletingKinds = []string{"realdebrid", "alldebrid", "torbox", "torrin"}

// takeupAttempt is a proven, committed uncached trial attempt naming id on
// scope, as a deferred or startup decision holds it.
func takeupAttempt(t *testing.T, scope *claimScope, id string) *claimAttempt {
	t.Helper()
	ans, prove := ruleAnswer(scope.kind)
	ans.itemID = id
	a := scope.begin()
	a.send(context.Background())
	a.ack(ans)
	if prove {
		a.prove(originCreated, proofPartial, map[string]string{"created_at": "x"})
	}
	a.noteTrial(reasonUncachedTrial)
	flushClaims(t, scope.w)
	return a
}

// sendsAt reports whether a's delete of id would leave at the wire now.
func sendsAt(a *claimAttempt, id string) bool {
	return guardRemove(a.lastCheck(context.Background(), reasonUncachedTrial, id)) == nil
}

// A pending delete's take-up guard lives as long as any registration of
// it: two removals of one item (a start and a live deferred decision, two
// starts, or one decision registered again inside the gate) share it, and
// a Play's take-up between the first completion and the last still keeps
// the item. Once every registration is done a fresh one starts untaken.
func TestRemovalPendingTakeupLifetime(t *testing.T) {
	type env struct {
		svc  *Service
		a, b *claimAttempt // two attempts naming T1
		c    *claimAttempt // an attempt naming T2
	}
	take := func(t *testing.T, e env, id string) {
		if !e.svc.reusePlayTrial(core.WithExplicitPlay(t.Context()), Payload{Provider: e.a.scope.providerID, TorrentID: id}, false) {
			t.Fatal("Play refused the item")
		}
	}
	for _, kind := range deletingKinds {
		for _, tc := range []struct {
			name string
			run  func(t *testing.T, e env) (survivor *claimAttempt, id string, sends bool)
		}{
			{"two registrations, first done, then a take-up", func(t *testing.T, e env) (*claimAttempt, string, bool) {
				doneA := e.a.pend("T1")
				_ = e.b.pend("T1")
				doneA()
				take(t, e, "T1")
				return e.b, "T1", false
			}},
			{"two registrations, second done, then a take-up", func(t *testing.T, e env) (*claimAttempt, string, bool) {
				_ = e.a.pend("T1")
				doneB := e.b.pend("T1")
				doneB()
				take(t, e, "T1")
				return e.a, "T1", false
			}},
			{"nested registration of one attempt, inner done, then a take-up", func(t *testing.T, e env) (*claimAttempt, string, bool) {
				_ = e.a.pend("T1")
				inner := e.a.pend("T1")
				inner()
				take(t, e, "T1")
				return e.a, "T1", false
			}},
			{"a done called twice does not end another registration", func(t *testing.T, e env) (*claimAttempt, string, bool) {
				doneA := e.a.pend("T1")
				_ = e.b.pend("T1")
				doneA()
				doneA()
				take(t, e, "T1")
				return e.b, "T1", false
			}},
			{"take-up of another item", func(t *testing.T, e env) (*claimAttempt, string, bool) {
				_ = e.a.pend("T1")
				_ = e.c.pend("T2")
				take(t, e, "T2")
				return e.a, "T1", true
			}},
			{"every registration done, then a fresh one", func(t *testing.T, e env) (*claimAttempt, string, bool) {
				doneA := e.a.pend("T1")
				doneB := e.b.pend("T1")
				take(t, e, "T1")
				doneA()
				doneB()
				_ = e.b.pend("T1")
				return e.b, "T1", true
			}},
		} {
			t.Run(kind+"/"+tc.name, func(t *testing.T) {
				scope := claimTestScope(store.OpenTest(t), kind, true)
				e := env{svc: &Service{playTrials: map[leaseKey]*playTrial{}}}
				scope.svc = e.svc
				e.a, e.b, e.c = takeupAttempt(t, scope, "T1"), takeupAttempt(t, scope, "T1"), takeupAttempt(t, scope, "T2")
				survivor, id, want := tc.run(t, e)
				if got := sendsAt(survivor, id); got != want {
					t.Fatalf("delete leaves %v, want %v", got, want)
				}
				if !want && !survivor.isTaken() {
					t.Fatal("the surviving registration was not marked taken")
				}
			})
		}
	}
}
