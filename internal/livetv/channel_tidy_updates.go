package livetv

import (
	"github.com/braedonsaunders/ether/internal/core"
	"sync"
)

// A cold observation is the first request for a display name if the viewer
// tuned directly after a restart. Finish it outside the playback goroutine.
// Coalesce concurrent requests, including changes on another node. No
// permanent worker, and no new work before the first display request.
type labelUpdates struct {
	mu                     sync.Mutex
	running, closed, again bool
	pending                []func()
	wg                     sync.WaitGroup
}

func (u *labelUpdates) close() {
	u.mu.Lock()
	u.closed = true
	u.mu.Unlock()
	u.wg.Wait()
}

func (s *Service) updateLabels(then func()) bool {
	u := &s.labelUpdates
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.closed || s.appAvailabilityContext == nil {
		return false
	}
	if then != nil {
		// Never let a burst of monitoring events retain unbounded session data.
		if len(u.pending) >= 256 {
			return false
		}
		u.pending = append(u.pending, then)
	}
	if u.running {
		if then == nil {
			u.again = true
		}
		return true
	}
	u.running = true
	u.wg.Add(1)
	go func() {
		defer u.wg.Done()
		for {
			_, err := s.currentLabels(s.appAvailabilityContext)
			u.mu.Lock()
			if u.again && !u.closed && err == nil {
				u.again = false
				u.mu.Unlock()
				continue
			}
			batch := u.pending
			u.pending = nil
			u.mu.Unlock()
			for _, send := range batch {
				send()
			}
			u.mu.Lock()
			if !u.again && len(u.pending) == 0 {
				u.running = false
				u.mu.Unlock()
				return
			}
			u.again = false
			u.mu.Unlock()
		}
	}()
	return true
}

func (s *Service) labelsPending() bool {
	if !s.tidyActive.Load() {
		return false
	}
	l := s.tidyIndex.Load()
	return l == nil || l.generation < s.labelEpoch.Load()
}

func (s *Service) withSessionLabel(observe func(*core.PlaySession, bool, string)) func(*core.PlaySession, bool, string) {
	return func(p *core.PlaySession, ended bool, problem string) {
		if p != nil && p.LiveChannel != nil && s.labelsPending() {
			copySession, ch := *p, *p.LiveChannel
			copySession.LiveChannel = &ch
			if s.updateLabels(func() { observe(s.sessionLabel(&copySession), ended, problem) }) {
				return
			}
		}
		observe(s.sessionLabel(p), ended, problem)
	}
}

// The configured index is read only during review or source work. A
// temporary outage leaves the last good artwork in place.
func (s *Service) installTidyArt(idx *channelLogoIndex) {
	if idx == nil || !s.tidyActive.Load() {
		return
	}
	s.lineupMu.Lock()
	defer s.lineupMu.Unlock()
	if old := s.tidyArt.Load(); old != nil && old.revision == idx.revision {
		return
	}
	if !s.tidyActive.Load() {
		return
	}
	s.tidyArt.Store(idx)
	s.lineupRev = -1
	if s.tidyIndex.Load() != nil {
		s.updateLabels(nil)
	}
}
