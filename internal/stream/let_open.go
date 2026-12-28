package stream

import (
	"context"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

const (
	// comfortable is how long before the player reads an article it can still
	// be ordered in peace.
	comfortable = 10 * time.Second
	// letOpenCheck is how often a held order looks whether it may go.
	letOpenCheck = 250 * time.Millisecond
)

// letOthersOpen holds back what a running film orders ahead while somebody else
// waits for a picture: its articles would take the connections and the line the
// other title needs. What the player reads within the next seconds is not held,
// so the film runs on.
func (e *Engine) letOthersOpen(ctx context.Context, prio core.Priority, fo fetchOpts) error {
	if fo.meter == nil || fo.meter.owner == nil || prio == core.PriorityLive {
		return nil
	}
	for (prio == core.PriorityPrefetch || fo.near != nil && fo.near() > comfortable) && e.anotherWaits(fo.meter.owner) {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(letOpenCheck):
		}
	}
	return nil
}

// anotherWaits reports whether a title is just being opened, or one other than
// self's is being read that has next to nothing in hand.
func (e *Engine) anotherWaits(self *source) bool {
	if e.openings.Load() > 0 {
		return true
	}
	if e.active.Load() <= 1 {
		return false
	}
	cutoff := time.Now().Add(-activeStreamWindow).UnixNano()
	found := false
	e.sources.Range(func(k, _ any) bool {
		s := k.(*source)
		found = s != self && s.waits.Load() && !s.playPaused.Load() && s.lastRead.Load() > cutoff && s.ctx.Err() == nil
		return !found
	})
	return found
}
