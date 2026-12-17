package debrid

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/clusterbus"
	"github.com/braedonsaunders/ether/internal/core"
)

// blockedCall is a provider request the fixture holds until the request
// ends, or the test does.
type blockedCall struct {
	entered, release chan struct{}
	running          chan struct{} // closed when the request has ended
	cancelled        bool
}

// block holds the first request hook sees; later ones pass.
func block(t *testing.T) (*blockedCall, func(context.Context)) {
	b := &blockedCall{entered: make(chan struct{}), release: make(chan struct{}), running: make(chan struct{})}
	t.Cleanup(func() { close(b.release) }) // before the fixture's server closes
	first := true
	return b, func(ctx context.Context) {
		if !first {
			return
		}
		first = false
		close(b.entered)
		select {
		case <-ctx.Done():
			b.cancelled = true
		case <-b.release:
		}
		close(b.running)
	}
}

// closeWithin closes s and fails unless Close returns within d.
func closeWithin(t *testing.T, s *Service, d time.Duration) {
	t.Helper()
	closed := make(chan struct{})
	go func() { s.Close(); close(closed) }()
	select {
	case <-closed:
	case <-time.After(d):
		t.Fatalf("Close still waiting after %v", d)
	}
}

// ended checks, when Close has returned, that s runs no removal work any
// more and that the held request was cancelled by Close, not let go. The
// fixture's server notices the cancelled request a moment later.
func (b *blockedCall) ended(t *testing.T, s *Service) {
	t.Helper()
	idle := make(chan struct{})
	go func() { s.cleanups.Wait(); close(idle) }()
	select {
	case <-idle:
	case <-time.After(100 * time.Millisecond):
		t.Fatal("Close returned while its removal work was still running")
	}
	select {
	case <-b.running:
	case <-time.After(2 * time.Second):
		t.Fatal("the request is still held at the provider")
	}
	if !b.cancelled {
		t.Fatal("the request ended without being cancelled")
	}
}

func removeStates(t *testing.T, e *adoptEnv) map[string]string {
	t.Helper()
	rows, err := e.db.Query(`SELECT claim_id, remove_state FROM debrid_claims`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var id, state string
		if err := rows.Scan(&id, &state); err != nil {
			t.Fatal(err)
		}
		out[id] = state
	}
	return out
}

// Close ends the removal work that runs off any caller before it returns,
// so none of it reaches the provider or the database after the database
// closes: a start's work and a deferred decision are cancelled where they
// are and waited for, nothing more starts, and rows a start had not
// reached stay due for the next one.
func TestRemovalServiceClose(t *testing.T) {
	for _, kind := range deletingKinds {
		t.Run(kind+"/a start, during the item's read", func(t *testing.T) {
			e := newAdoptEnv(t, kind, 0)
			e.crashed()
			// A second due row, another trial's item, after the first.
			if _, err := e.db.Exec(`INSERT INTO debrid_claims (claim_id, provider_id, provider_kind, account_fp, info_hash, node_id, install_id, purpose, state, sent_at, acked_at, item_id, item_kind, origin, proof, outcome, cached_only, remove_state, cleanup_due)
SELECT 'second', provider_id, provider_kind, account_fp, ?, node_id, install_id, purpose, state, sent_at+1, acked_at, '78', item_kind, origin, proof, outcome, cached_only, remove_state, cleanup_due FROM debrid_claims`, strings.Repeat("cd", 20)); err != nil {
				t.Fatal(err)
			}
			b, hook := block(t)
			e.f.onItem.Store(hook)
			s := e.f.service(e.db, nil)
			<-b.entered
			closeWithin(t, s, 10*time.Second)
			b.ended(t, s)
			if got := e.f.removes.Load(); got != 0 {
				t.Fatalf("deletes %d, want 0", got)
			}
			states := removeStates(t, e)
			if states["second"] != removeDue {
				t.Fatalf("rows %v: the row the start had not reached is no longer due", states)
			}
		})
		t.Run(kind+"/a deferred decision, in the provider's delete", func(t *testing.T) {
			e := newAdoptEnv(t, kind, 1) // a cluster node defers every delete
			b, hook := block(t)
			e.f.onDelete.Store(hook)
			if err := e.f.run(core.WithExplicitPlay(t.Context()), e.a); err == nil {
				t.Fatal("trial cached")
			}
			<-b.entered
			closeWithin(t, e.a, 10*time.Second)
			b.ended(t, e.a)
		})
		t.Run(kind+"/a start after Close", func(t *testing.T) {
			e := newAdoptEnv(t, kind, 2)
			e.crashed()
			s := e.f.service(e.db, nil) // a start for node "" finds nothing
			s.cleanups.Wait()
			closeWithin(t, s, 10*time.Second)
			s.SetCluster(clusterbus.NewHub().Node("a"))
			s.cleanups.Wait()
			time.Sleep(50 * time.Millisecond)
			if got := e.f.removes.Load(); got != 0 {
				t.Fatalf("deletes %d after Close, want 0", got)
			}
			if states := removeStates(t, e); len(states) != 1 || states[firstKey(states)] != removeDue {
				t.Fatalf("rows %v, want the row still due", states)
			}
			closeWithin(t, s, time.Second) // again
		})
	}
	// The claim writer stalled in a statement: Close still returns within
	// its drain budget, and the deferred decision waiting on its record
	// ends with it.
	t.Run("a stalled writer", func(t *testing.T) {
		e := newAdoptEnv(t, "realdebrid", 1)
		recording := make(chan struct{})
		var first bool
		setBeforeWrite(e.a.claims, func(ctx context.Context) bool {
			kind, _ := ctx.Value(claimOpKindKey{}).(string)
			if kind == "removing" && !first {
				first = true
				close(recording)
				<-ctx.Done()
			}
			return true
		})
		if err := e.f.run(core.WithExplicitPlay(t.Context()), e.a); err == nil {
			t.Fatal("trial cached")
		}
		<-recording
		closeWithin(t, e.a, claimDrainWait+5*time.Second)
		if got := e.f.removes.Load(); got != 0 {
			t.Fatalf("deletes %d, want 0", got)
		}
	})
}

func firstKey(m map[string]string) string {
	for k := range m {
		return k
	}
	return ""
}
