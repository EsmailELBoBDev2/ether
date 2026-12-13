package state

import (
	"context"
	"errors"
	"sort"
	"sync"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

// pendingWrites serializes and coalesces watch changes by viewer and item.
// It is used for standalone SQLite, where another writer can hold the gate
// long enough to outlive a player's final request.
const pendingCapacity = 4096

type pendingWrite struct {
	progress progressWrite
	received time.Time
	kind     watchActionKind
	seq      uint64
}
type pendingWrites struct {
	mu      sync.Mutex
	entries map[progressKey]pendingWrite
	seq     uint64
	closed  bool
	wake    chan struct{}
	stop    chan struct{}
	done    chan struct{}
	s       *State
}

func newPendingWrites(s *State) *pendingWrites {
	// Pending revisions may be embedded in durable row views. Start each
	// queue with a fresh sequence range so a crash cannot revive an old one.
	p := &pendingWrites{s: s, seq: uint64(time.Now().UnixNano()), entries: make(map[progressKey]pendingWrite), wake: make(chan struct{}, 1), stop: make(chan struct{}), done: make(chan struct{})}
	go p.run()
	return p
}
func (p *pendingWrites) put(k progressKey, w pendingWrite) (bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return false, errors.New("state: pending writes closed")
	}
	old, ok := p.entries[k]
	if !ok && len(p.entries) >= pendingCapacity {
		p.s.log.Warn("state: pending watch writes full", "capacity", pendingCapacity)
		return false, errors.New("state: pending watch writes full")
	}
	w.progress.kind = w.kind
	w.received = w.progress.at
	if ok {
		if w.received.Before(old.received) {
			return false, nil
		}
		var keep bool
		w.progress, keep = mergePendingWatch(old.progress, w.progress, p.s.ResumeAfter())
		if !keep {
			return false, nil
		}
	}
	p.seq++
	w.seq = p.seq
	p.entries[k] = w
	p.s.gen.Add(1)
	select {
	case p.wake <- struct{}{}:
	default:
	}
	return true, nil
}
func (p *pendingWrites) latestAt(k progressKey) time.Time {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.entries[k].progress.at
}

func (p *pendingWrites) snapshot(user int64, keys []core.RatingKey) map[core.RatingKey]pendingWrite {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make(map[core.RatingKey]pendingWrite)
	for _, key := range keys {
		if w, ok := p.entries[progressKey{user, key}]; ok {
			out[key] = w
		}
	}
	return out
}
func (p *pendingWrites) userKeys(user int64) []core.RatingKey {
	p.mu.Lock()
	defer p.mu.Unlock()
	var keys []core.RatingKey
	for k := range p.entries {
		if k.user == user {
			keys = append(keys, k.key)
		}
	}
	return keys
}
func (p *pendingWrites) next() (progressKey, pendingWrite, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	var key progressKey
	var w pendingWrite
	found := false
	for k, v := range p.entries {
		if !found || v.seq < w.seq {
			key, w, found = k, v, true
		}
	}
	return key, w, found
}
func (p *pendingWrites) apply(ctx context.Context, k progressKey, w pendingWrite) error {
	return p.s.applyWatchChain(ctx, k, w.progress, true)
}
func (p *pendingWrites) remove(k progressKey, seq uint64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if w, ok := p.entries[k]; ok && w.seq == seq {
		delete(p.entries, k)
	}
}

// A producer can extend the chain while its former head is flushing.
// Keep only the newer actions in the queue, leaving read snapshots intact.
func (p *pendingWrites) acknowledge(k progressKey, applied pendingWrite) {
	p.mu.Lock()
	defer p.mu.Unlock()
	w, ok := p.entries[k]
	if !ok {
		return
	}
	if w.seq == applied.seq {
		delete(p.entries, k)
		return
	}
	actions := watchActions(w.progress.before, applied.progress.at)
	var before *progressWrite
	for i := len(actions) - 1; i >= 0; i-- {
		action := *actions[i]
		action.before = before
		before = &action
	}
	w.progress.before = before
	p.entries[k] = w
}

func (p *pendingWrites) run() {
	defer close(p.done)
	for {
		k, w, ok := p.next()
		if !ok {
			select {
			case <-p.stop:
				return
			case <-p.wake:
				continue
			}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
		err := p.apply(ctx, k, w)
		cancel()
		if err == nil {
			p.acknowledge(k, w)
			continue
		}
		if !store.IsWriteContention(err) {
			// Only a busy writer is worth waiting for; any other failure would
			// hold every later watch write behind this one forever.
			p.s.log.Warn("state: dropping watch write that cannot be applied", "user", k.user, "key", k.key, "kind", w.kind, "err", err)
			p.remove(k, w.seq)
			continue
		}
		timer := time.NewTimer(100 * time.Millisecond)
		select {
		case <-p.stop:
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}
func (p *pendingWrites) close(ctx context.Context) error {
	p.mu.Lock()
	if !p.closed {
		p.closed = true
		close(p.stop)
	}
	p.mu.Unlock()
	select {
	case <-p.done:
	case <-ctx.Done():
		p.s.log.Warn("state: pending watch writes could not be flushed", "err", ctx.Err())
		return ctx.Err()
	}
	for {
		k, w, ok := p.next()
		if !ok {
			return nil
		}
		if err := p.apply(ctx, k, w); err != nil {
			if store.IsWriteContention(err) {
				p.s.log.Warn("state: pending watch writes could not be flushed", "err", err)
				return err
			}
			p.s.log.Warn("state: dropping watch write that cannot be applied", "user", k.user, "key", k.key, "kind", w.kind, "err", err)
		}
		p.remove(k, w.seq)
	}
}
func sortPendingStatuses(statuses []core.WatchStatus) {
	sort.SliceStable(statuses, func(i, j int) bool {
		if statuses[i].LastViewedAt.Equal(statuses[j].LastViewedAt) {
			return statuses[i].UpdatedAt.After(statuses[j].UpdatedAt)
		}
		return statuses[i].LastViewedAt.After(statuses[j].LastViewedAt)
	})
}
