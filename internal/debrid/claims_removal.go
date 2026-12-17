package debrid

import (
	"context"
	"database/sql"
	"strings"
	"time"
)

// The removal gate's deferred decisions. An inline removal decided while
// its claim's ack or proof write is still queued never waits for them:
// the caller treats the item as handled, exactly as after today's delete,
// and the decision runs again once the writes are known. Before the
// delete leaves, the claim records that a delete may follow (remove_state
// "removing") and that record must commit: a restart can then never send
// a second delete. Only the settlement that records the uncached outcome
// of such a trial arms cleanup_due (remove_state "due"), so a start after a
// crash finishes exactly those removals, through the same rule.

const (
	removeDue      = "due"      // the settlement armed the startup cleanup
	removeStarting = "removing" // a delete may have left
)

// keepClaimWait is how long Keep work, never Play, may wait for its
// claim's writes before a removal decision.
var keepClaimWait = 100 * time.Millisecond

// issue records that a delete of the attempt's item may leave now, so a
// later settlement does not arm the startup cleanup. A decision made after
// the attempt's settlement may have armed it (a deferred or restarted
// one) first records that the delete may leave and waits for that record:
// false means the delete must not leave.
func (a *claimAttempt) issue(ctx context.Context) bool {
	if a == nil {
		return true
	}
	a.mu.Lock()
	a.issued = true
	deferred := a.deferred
	a.mu.Unlock()
	return !deferred || a.markRemoving(ctx)
}

// waitKnown waits at most d for the claim's queued writes, reporting
// whether they are known.
func (a *claimAttempt) waitKnown(ctx context.Context, d time.Duration) bool {
	if a == nil {
		return true
	}
	done := make(chan struct{})
	a.whenKnown(func() { close(done) })
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-done:
		return true
	case <-t.C:
	case <-ctx.Done():
	}
	return false
}

// deferRemoval decides the removal again once the claim's writes are
// known, off the caller's goroutine.
func (r AcquireRequest) deferRemoval(ctx context.Context, att *claimAttempt, reason claimReason, id string, inUse func(context.Context, string) bool, remove func(context.Context, string) error) {
	s := att.scope
	att.mu.Lock()
	att.deferred = true
	att.mu.Unlock()
	s.removals.Add(1)
	att.whenKnown(func() {
		go func() {
			defer s.removals.Done()
			ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			defer cancel()
			snap, err := removeProviderItem(ctx, att, reason, id, r.RemoveUncached, inUse, remove)
			if snap.deferred { // a later proof write is queued again: keep it
				snap.key.Veto = vetoRule
			}
			removed := snap.key.Veto == "" && err == nil
			if removed {
				att.removed(reason)
			}
			snap.report(s.kind, removed)
		}()
	})
}

// markRemoving records that a delete of the item may follow and waits for
// that record to change the row; false means the delete must not leave.
// It also disarms a settlement's cleanup_due written before it.
func (a *claimAttempt) markRemoving(ctx context.Context) bool {
	done := make(chan bool, 1)
	var rows int64
	a.writeOp(claimOp{kind: "removing", query: `UPDATE debrid_claims SET cleanup_due=0, remove_state=?, remove_started_at=?, revision=revision+1 WHERE claim_id=? AND removed_at=0 AND remove_state IN ('', ?)`,
		args: []any{removeStarting, a.scope.now().UnixMilli(), a.id, removeDue}, rows: func(n int64) { rows = n },
		after: func(err error) { done <- err == nil && rows == 1 && !a.lost.Load() }})
	select {
	case ok := <-done:
		return ok
	case <-ctx.Done():
		return false
	}
}

// claimCleanup is what one startup cleanup reads from the Service, taken
// on the caller's goroutine.
type claimCleanup struct {
	nodeID, install string
	db              *sql.DB
	w               *claimWriter
	start           time.Time
	now             func() time.Time
}

func (s *Service) claimCleanup(nodeID string) (claimCleanup, bool) {
	c := claimCleanup{nodeID: nodeID, install: s.opts.InstallID, db: s.db, w: s.claims, start: s.claimsStart, now: s.now}
	return c, c.w != nil && c.db != nil && c.install != ""
}

func (s *Service) startClaimCleanup(nodeID string) {
	c, ok := s.claimCleanup(nodeID)
	if !ok {
		return
	}
	s.cleanups.Add(1)
	go func() {
		defer s.cleanups.Done()
		s.finishClaimCleanup(context.Background(), c)
	}()
}

// finishClaimCleanup finishes, through the removal rule, the removals a
// crash left between a settlement that armed them and their delete: only
// this installation's rows written by nodeID before this start, still
// inside their window. A row whose delete may already have left
// ("removing") is never sent again.
func (s *Service) finishClaimCleanup(ctx context.Context, c claimCleanup) {
	now := c.now()
	rows, err := c.db.QueryContext(ctx, `SELECT claim_id, provider_id, provider_kind, account_fp, info_hash, item_id, item_kind, origin, proof, acked_at FROM debrid_claims
WHERE remove_state=? AND removed_at=0 AND state=? AND outcome='not-cached' AND purpose=? AND cached_only=1 AND install_id=? AND node_id=? AND sent_at<? AND cleanup_due>=?`,
		removeDue, claimAcked, purposeTrial, c.install, c.nodeID, c.start.UnixMilli(), now.UnixMilli())
	if err != nil {
		s.log.Debug("debrid: read unfinished claim cleanup", "err", err)
		return
	}
	type due struct {
		claimID, provider, kind, account, hash, item, itemKind, origin, proof string
		ackedAt                                                               int64
	}
	var all []due
	for rows.Next() {
		var d due
		if err := rows.Scan(&d.claimID, &d.provider, &d.kind, &d.account, &d.hash, &d.item, &d.itemKind, &d.origin, &d.proof, &d.ackedAt); err != nil {
			break
		}
		all = append(all, d)
	}
	rows.Close()
	for _, d := range all {
		e := s.entryByID(d.provider)
		if e == nil || e.config().Kind != d.kind || e.accountFP() != d.account {
			continue // another account now: nothing proves the item is ours there
		}
		scope := &claimScope{svc: s, w: c.w, now: c.now, providerID: d.provider, kind: d.kind, accountFP: d.account,
			installID: c.install, purpose: purposeTrial, cachedOnly: true}
		a := &claimAttempt{scope: scope, id: d.claimID, sent: true, answered: true, state: claimAcked, itemID: d.item, itemKind: d.itemKind,
			origin: d.origin, proof: d.proof, ackedAt: time.UnixMilli(d.ackedAt), ackCommitted: true, trial: reasonUncachedTrial, deferred: true}
		a.saved.Store(true)
		// Another claim naming the item or its hash (another acquisition
		// reused, reconciled or added it again), an acquisition of the hash
		// running now, or a lease keeps it, as they do inline.
		inUse := func(ctx context.Context, id string) bool {
			running := false
			if p := e.api; p != nil {
				if !p.mu.TryLock() {
					return false
				}
				running = p.acquiring[strings.ToLower(d.hash)] != nil
				p.mu.Unlock()
			}
			var others int
			if err := c.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM debrid_claims WHERE account_fp=? AND (item_id=? OR info_hash=?) AND claim_id<>?`, d.account, id, d.hash, d.claimID).Scan(&others); running || err != nil || others > 0 {
				return false
			}
			lease := s.mayRemove(d.provider)
			return lease == nil || lease(ctx, id)
		}
		rctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		snap, err := removeProviderItem(rctx, a, reasonUncachedTrial, d.item, s.Config().RemoveUncached, inUse, e.p.Remove)
		cancel()
		removed := snap.key.Veto == "" && !snap.deferred && err == nil
		if removed {
			a.removed(reasonUncachedTrial)
		}
		snap.report(d.kind, removed)
	}
}
