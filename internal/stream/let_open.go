package stream

import (
	"sync"
	"time"
)

// While somebody waits for a picture, a running film orders only what its own
// player reads within the next seconds. The rest would take the connections and
// the line the other title needs. Held back is what is not ordered yet, so it
// keeps no worker busy, and nobody can come to wait for it.
//
// Somebody waits from Play or a jump until a few seconds of film are in hand,
// and never longer than letOpenAtMost: on a line that cannot carry both, or for
// a player that never holds much, the running film would otherwise lose its
// reserve for good.
const (
	// comfortable is how long before the player reads an article it can still
	// be ordered in peace.
	comfortable = 10 * time.Second
	// letOpenAtMost is how long one Play, jump or opening article counts.
	letOpenAtMost = 15 * time.Second
	// letOpenCheck is how often a film looks whether it may order again.
	letOpenCheck = 250 * time.Millisecond
)

// noteOpening counts an article a title needs to open until it is called back.
func (e *Engine) noteOpening() (done func()) {
	e.openings.Add(1)
	end := sync.OnceFunc(func() { e.openings.Add(-1) })
	t := time.AfterFunc(letOpenAtMost, end)
	return func() {
		t.Stop()
		end()
	}
}

// anotherWaits reports whether a title is being opened, or somebody waits for
// the picture of one other than self's.
func (e *Engine) anotherWaits(self *source) bool {
	if e.openings.Load() > 0 {
		return true
	}
	if e.active.Load() <= 1 {
		return false
	}
	now := time.Now().UnixNano()
	found := false
	e.sources.Range(func(k, _ any) bool {
		s := k.(*source)
		found = s != self && s.waitsUntil.Load() > now && !s.playPaused.Load() && s.ctx.Err() == nil
		return !found
	})
	return found
}

// orderLater has the near read-ahead look again soon.
func (s *source) orderLater() {
	if s.letsOpen.Swap(true) {
		return
	}
	time.AfterFunc(letOpenCheck, func() {
		s.letsOpen.Store(false)
		s.kickReadAhead()
	})
}
