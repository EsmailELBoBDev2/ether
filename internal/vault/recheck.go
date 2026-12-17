package vault

import (
	"context"
	"crypto/rand"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

// StaleHealth lists live Usenet records whose Dead health no longer
// speaks for the current providers: it was seen on other providers, or
// without a scope. after is the last key seen ("" to start); records come
// in key order.
type StaleHealth interface {
	StaleDead(ctx context.Context, after Key, limit int) ([]Entry, error)
}

// staleDeadSQL is an ordered keyset walk from the cursor over live Dead
// records; the partial index vault_list_health(health, key) WHERE dead=0
// can serve it, so a walk need not read healthy rows or sort.
const staleDeadSQL = `SELECT key,health,health_at,outcome_scope FROM vault_releases
	WHERE key>? AND dead=0 AND kind=? AND health=? AND outcome_scope NOT IN (?,?)
	ORDER BY key LIMIT ?`

func (v *library) staleArgs(after Key, limit int) []any {
	cur := v.providerScope()
	return []any{after, KindUsenet, HealthDead, cur, PlaybackScopePrefix + cur, limit}
}

func (v *library) StaleDead(ctx context.Context, after Key, limit int) ([]Entry, error) {
	if v.providerScope() == "" {
		return nil, nil
	}
	rows, err := v.DB.QueryContext(ctx, staleDeadSQL, v.staleArgs(after, limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Entry
	for rows.Next() {
		var e Entry
		var healthAt int64
		if err = rows.Scan(&e.Key, &e.Health, &healthAt, &e.Scope); err != nil {
			return nil, err
		}
		if healthAt > 0 {
			e.HealthAt = time.Unix(healthAt, 0)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// recheckPerHour bounds the checks an hour.
const recheckPerHour = 32

// recheckTimeout bounds one stored-bytes check.
const recheckTimeout = 30 * time.Second

// recheckLockoutPoll is how often a walk paused by a provider lockout looks
// again; recheckOwnerRetry how often a node whose walk another node owns
// tries to take it over. A kick wakes either at once.
const (
	recheckLockoutPoll = 5 * time.Minute
	recheckOwnerRetry  = 10 * time.Minute
)

// recheckLeaseGrace is how long the walk's hold outlasts the pause its
// holder announced: a holder that stops answering frees the walk that long
// after its pause would have ended.
const recheckLeaseGrace = 2 * time.Minute

// Rechecker checks stale Dead records again from their stored bytes after
// the providers change: no grabs, at most recheckPerHour checks an hour
// across every node that shares the vault, since only the node owning the
// walk checks anything.
type Rechecker struct {
	store  Store
	verify Verifier
	scope  func() (string, bool)
	log    *slog.Logger
	now    func() time.Time
	// wait pauses d; it returns early (woken) on wake, and alive is false
	// once ctx ends.
	wait   func(ctx context.Context, d time.Duration, wake <-chan struct{}) (woken, alive bool)
	onIdle func() // tests: the walk went idle
	// lease holds the deployment's one walk (the store's; nil: this node
	// alone walks, paced by lastCheck); node names this rechecker in it.
	lease RecheckLease
	node  string

	kick   chan struct{}
	start  sync.Once
	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}

	// The walk, owned by the loop.
	pass      string
	cursor    Key
	started   time.Time
	uncertain bool
	lastCheck time.Time // without a lease only
}

// claim takes or renews the walk until hold from now; with pace, wait is
// how long until pace has passed since the deployment's last check.
func (r *Rechecker) claim(ctx context.Context, hold, pace time.Duration) (owned bool, wait time.Duration) {
	if r.lease == nil {
		if pace > 0 && !r.lastCheck.IsZero() {
			wait = max(0, r.lastCheck.Add(pace).Sub(r.now()))
		}
		return true, wait
	}
	owned, wait, err := r.lease.ClaimRecheck(ctx, r.node, hold, pace)
	if err != nil {
		r.log.Debug("vault recheck: claim the walk", "err", err)
		return false, 0
	}
	return owned, wait
}

// stamp records that a check begins now; false: the walk is no longer
// this node's, and nothing may be checked.
func (r *Rechecker) stamp(ctx context.Context, hold time.Duration) bool {
	if r.lease == nil {
		r.lastCheck = r.now()
		return true
	}
	owned, err := r.lease.StampRecheck(ctx, r.node, hold)
	if err != nil {
		r.log.Debug("vault recheck: renew the walk", "err", err)
	}
	return owned && err == nil
}

// lose drops the walk another node now holds; a later hold starts afresh.
func (r *Rechecker) lose() {
	r.pass, r.cursor, r.uncertain = "", "", false
}

func (r *Rechecker) giveBack() {
	if r.lease == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.ctx), 5*time.Second)
	defer cancel()
	if err := r.lease.ReleaseRecheck(ctx, r.node); err != nil {
		r.log.Debug("vault recheck: give the walk back", "err", err)
	}
}

func NewRechecker(s Store, v Verifier, scope func() (string, bool), log *slog.Logger) *Rechecker {
	ctx, cancel := context.WithCancel(context.Background())
	if log == nil {
		log = slog.Default()
	}
	log = log.With("component", "vault-recheck")
	lease, _ := s.(RecheckLease)
	return &Rechecker{store: s, verify: v, scope: scope, log: log, now: time.Now, wait: sleepCtx, lease: lease, node: rand.Text(),
		kick: make(chan struct{}, 1), ctx: ctx, cancel: cancel, done: make(chan struct{})}
}

func sleepCtx(ctx context.Context, d time.Duration, wake <-chan struct{}) (bool, bool) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false, false
	case <-t.C:
		return false, true
	case <-wake:
		return true, true
	}
}

// Kick starts a walk: at startup and when the providers change. A walk
// that finds nothing to check stops at once.
func (r *Rechecker) Kick() {
	r.start.Do(func() { go r.loop() })
	select {
	case r.kick <- struct{}{}:
	default:
	}
}

// Close stops the walk.
func (r *Rechecker) Close() {
	r.cancel()
	started := true
	r.start.Do(func() { started = false })
	if started {
		<-r.done
	}
}

func (r *Rechecker) loop() {
	defer close(r.done)
	defer r.giveBack()
	for {
		select {
		case <-r.ctx.Done():
			return
		case <-r.kick:
		}
		for {
			pause, idle := r.step(r.ctx)
			if idle {
				r.giveBack()
				if r.onIdle != nil {
					r.onIdle()
				}
				break
			}
			// A kick ends any wait early; the next step still keeps the
			// pace and resumes or restarts the walk as the scope says.
			if _, alive := r.wait(r.ctx, pause, r.kick); !alive {
				return
			}
		}
	}
}

// step checks at most one stale record. It returns the pause before the
// next step, or idle when nothing is left to check. A walk visits every
// stale record once, in key order; records left uncertain are
// tried again by the next walk, at most one walk an hour. Only the node
// holding the deployment's walk checks anything, and no check begins
// sooner than recheckPerHour allows after the deployment's last, however
// often the walk is woken or changes hands. While a provider is locked out
// the walk pauses where it is (nothing is listed, checked or skipped) and
// this node gives the walk back, so another node may carry on.
func (r *Rechecker) step(ctx context.Context) (time.Duration, bool) {
	gap := time.Hour / recheckPerHour
	lister, ok := r.store.(StaleHealth)
	scope, locked := r.scope()
	if !ok || scope == "" {
		r.giveBack()
		return 0, true
	}
	if locked {
		// A lockout here may be this node's alone: give the walk back (the
		// last check's time stays) so a node that can check takes it.
		r.giveBack()
		return recheckLockoutPoll, false
	}
	owned, wait := r.claim(ctx, gap+recheckLeaseGrace, gap)
	if !owned {
		r.lose()
		return recheckOwnerRetry, false
	}
	if scope != r.pass {
		r.pass, r.cursor, r.started, r.uncertain = scope, "", r.now(), false
	}
	if wait > 0 {
		return wait, false
	}
	list, err := lister.StaleDead(ctx, r.cursor, 1)
	if err != nil {
		r.log.Debug("vault recheck: list", "err", err)
		return gap, false
	}
	if len(list) == 0 {
		if !r.uncertain {
			r.pass = ""
			r.giveBack()
			return 0, true
		}
		if wait := r.started.Add(time.Hour).Sub(r.now()); wait > 0 {
			if owned, _ := r.claim(ctx, wait+recheckLeaseGrace, 0); !owned {
				r.lose()
				return recheckOwnerRetry, false
			}
			return wait, false
		}
		r.cursor, r.started, r.uncertain = "", r.now(), false
		return 0, false
	}
	e := list[0]
	r.cursor = e.Key
	settled, lost := r.check(ctx, e, scope, gap+recheckLeaseGrace)
	if lost {
		r.lose()
		return recheckOwnerRetry, false
	}
	if !settled {
		r.uncertain = true
	}
	return gap, false
}

// check verifies e from its stored bytes and stores a definitive answer
// made on scope. settled is false when there is none. A record removed
// since the listing is settled; a missing payload is not, since a peer
// may still hold it. The pace counts from the verification itself, which
// begins only while this node still holds the walk (lost: it does not).
func (r *Rechecker) check(ctx context.Context, e Entry, scope string, hold time.Duration) (settled, lost bool) {
	hs, ok := r.store.(HealthScope)
	if !ok {
		return false, false
	}
	rec, err := r.store.Get(ctx, e.Key)
	if errors.Is(err, ErrNotFound) {
		return true, false
	}
	if err != nil {
		return false, false
	}
	if !r.stamp(ctx, hold) {
		return false, true
	}
	// Background work: its requests queue behind Play's on every provider.
	cctx := core.WithBackgroundBudget(ctx, func(context.Context, string, string, int64) error { return nil })
	cctx, cancel := context.WithTimeout(cctx, recheckTimeout)
	healthy, err := VerifyRecord(cctx, rec, r.verify)
	cancel()
	if err != nil && !errors.Is(err, core.ErrNotMediaFile) {
		return false, false
	}
	if after, lockedAfter := r.scope(); after != scope || lockedAfter {
		return false, false // the providers changed meanwhile
	}
	h := HealthDead
	if healthy && err == nil {
		h = HealthOK
	}
	_, err = hs.MarkCheckedHealthIfUnchanged(ctx, e, h, scope)
	return err == nil, false
}
