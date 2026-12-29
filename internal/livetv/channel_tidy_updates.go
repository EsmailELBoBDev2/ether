package livetv

import (
	"sync"

	"github.com/braedonsaunders/ether/internal/core"
)

// A cold observation is the first request for a display name if the viewer
// tuned directly after a restart. Finish it outside the playback goroutine.
// Coalesce concurrent requests, including changes on another node. No
// permanent worker, and no new work before the first display request.
type labelUpdates struct {
	mu                     sync.Mutex
	running, closed, again bool
	pending                []labelDelivery
	wg                     sync.WaitGroup
}

func (u *labelUpdates) close() {
	u.mu.Lock()
	u.closed = true
	u.mu.Unlock()
	u.wg.Wait()
}

type labelDelivery struct {
	send    func()
	session string
}

func (s *Service) updateLabels(then func()) bool {
	return s.enqueueLabel(labelDelivery{send: then})
}

func (s *Service) enqueueLabel(item labelDelivery) bool {
	u := &s.labelUpdates
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.closed || s.appAvailabilityContext == nil {
		return false
	}
	if item.send != nil {
		// A heartbeat may replace a later heartbeat for this session, but its
		// first observation and its end must always drain in order. A ready
		// snapshot does not let new events overtake a batch still in delivery.
		if len(u.pending) >= 256 && item.session != "" {
			last := -1
			for i := len(u.pending) - 1; i >= 0; i-- {
				if u.pending[i].session != item.session {
					continue
				}
				if last >= 0 {
					// Drop only the superseded heartbeat, preserving order across sessions.
					copy(u.pending[last:], u.pending[last+1:])
					u.pending[len(u.pending)-1] = item
					return true
				}
				last = i
			}
		}
		u.pending = append(u.pending, item)
	}
	if u.running {
		if item.send == nil {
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
			for _, delivery := range batch {
				delivery.send()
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

func (s *Service) deliveringLabels() bool {
	u := &s.labelUpdates
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.running
}

func (s *Service) withSessionLabel(observe func(*core.PlaySession, bool, string)) func(*core.PlaySession, bool, string) {
	return func(p *core.PlaySession, ended bool, problem string) {
		if p != nil && p.LiveChannel != nil && (s.labelsPending() || s.deliveringLabels()) {
			copySession, ch := *p, *p.LiveChannel
			copySession.LiveChannel = &ch
			item := labelDelivery{send: func() { observe(s.sessionLabel(&copySession), ended, problem) }}
			if !ended && problem == "" {
				item.session = p.ID
			}
			if s.enqueueLabel(item) {
				return
			}
		}
		observe(s.sessionLabel(p), ended, problem)
	}
}

// The configured index is read only during review or source work. A
// temporary outage leaves the last good artwork in place.
func (s *Service) installTidyArt(idx *channelLogoIndex) {
	if idx == nil {
		return
	}
	s.reviewLogoMu.Lock()
	defer s.reviewLogoMu.Unlock()
	// Imports may finish out of order even without a URL change.
	if idx.request < s.logoPublished || !s.currentLogoConfig(idx) {
		return
	}
	s.cacheReviewIndex(idx)
	s.reviewVersion.Add(1)
	s.lineupMu.Lock()
	defer s.lineupMu.Unlock()
	if !s.tidyActive.Load() {
		return
	}
	old := s.tidyArt.Swap(idx)
	if old != nil && old.revision == idx.revision {
		return
	}
	s.lineupRev = -1
	if s.tidyIndex.Load() != nil {
		s.updateLabels(nil)
	}
}
