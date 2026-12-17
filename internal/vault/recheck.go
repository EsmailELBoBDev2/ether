package vault

import (
	"context"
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
	// own takes the deployment's one walk (nil: this node always owns it);
	// release gives it back. Owned by the loop.
	own     func(context.Context) (release func(), ok bool, err error)
	release func()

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
	lastCheck time.Time
}

// SetOwner makes the walk exclusive across the nodes sharing the vault:
// own takes it without waiting (ok false while another node holds it).
// The walk is held from its first step until it goes idle or the
// rechecker closes, waits included, so the deployment keeps one pace.
// Call before Kick.
func (r *Rechecker) SetOwner(own func(context.Context) (release func(), ok bool, err error)) {
	r.own = own
}

// owned reports whether this node holds the walk, taking it if free.
func (r *Rechecker) owned() bool {
	if r.own == nil || r.release != nil {
		return true
	}
	release, ok, err := r.own(r.ctx)
	if err != nil || !ok {
		if err != nil {
			r.log.Debug("vault recheck: take the walk", "err", err)
		}
		return false
	}
	if release == nil {
		release = func() {}
	}
	r.release = release
	return true
}

func (r *Rechecker) giveBack() {
	if r.release != nil {
		r.release()
		r.release = nil
	}
}

func NewRechecker(s Store, v Verifier, scope func() (string, bool), log *slog.Logger) *Rechecker {
	ctx, cancel := context.WithCancel(context.Background())
	if log == nil {
		log = slog.Default()
	}
	log = log.With("component", "vault-recheck")
	return &Rechecker{store: s, verify: v, scope: scope, log: log, now: time.Now, wait: sleepCtx,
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
			pause, idle := recheckOwnerRetry, false
			if r.owned() { // else another node walks: look again later
				pause, idle = r.step(r.ctx)
			}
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
// tried again by the next walk, at most one walk an hour. No check comes
// sooner than recheckPerHour allows after the last, however often the walk
// is woken. While a provider is locked out the walk pauses where it is:
// nothing is listed, checked or skipped.
func (r *Rechecker) step(ctx context.Context) (time.Duration, bool) {
	gap := time.Hour / recheckPerHour
	lister, ok := r.store.(StaleHealth)
	scope, locked := r.scope()
	if !ok || scope == "" {
		return 0, true
	}
	if scope != r.pass {
		r.pass, r.cursor, r.started, r.uncertain = scope, "", r.now(), false
	}
	if locked {
		return recheckLockoutPoll, false
	}
	if wait := r.lastCheck.Add(gap).Sub(r.now()); !r.lastCheck.IsZero() && wait > 0 {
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
			return 0, true
		}
		if wait := r.started.Add(time.Hour).Sub(r.now()); wait > 0 {
			return wait, false
		}
		r.cursor, r.started, r.uncertain = "", r.now(), false
		return 0, false
	}
	e := list[0]
	r.cursor = e.Key
	r.lastCheck = r.now()
	if !r.check(ctx, e, scope) {
		r.uncertain = true
	}
	return gap, false
}

// check verifies e from its stored bytes and stores a definitive answer
// made on scope. It reports false when there is none. A record removed
// since the listing is settled; a missing payload is not, since a peer
// may still hold it.
func (r *Rechecker) check(ctx context.Context, e Entry, scope string) bool {
	hs, ok := r.store.(HealthScope)
	if !ok {
		return false
	}
	rec, err := r.store.Get(ctx, e.Key)
	if errors.Is(err, ErrNotFound) {
		return true
	}
	if err != nil {
		return false
	}
	// Background work: its requests queue behind Play's on every provider.
	cctx := core.WithBackgroundBudget(ctx, func(context.Context, string, string, int64) error { return nil })
	cctx, cancel := context.WithTimeout(cctx, recheckTimeout)
	healthy, err := VerifyRecord(cctx, rec, r.verify)
	cancel()
	if err != nil && !errors.Is(err, core.ErrNotMediaFile) {
		return false
	}
	if after, lockedAfter := r.scope(); after != scope || lockedAfter {
		return false // the providers changed meanwhile
	}
	h := HealthDead
	if healthy && err == nil {
		h = HealthOK
	}
	_, err = hs.MarkCheckedHealthIfUnchanged(ctx, e, h, scope)
	return err == nil
}
