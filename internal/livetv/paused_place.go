package livetv

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

// pausedPlace belongs to a viewer who had a picture and now only asks for the
// playlist, as many players do while they are paused. The channel stays until
// somebody else needs its place: the limits on streams stop counting it at once,
// and its connection to the provider and its encoder go to whoever asks for them.
type pausedPlace struct {
	asked   atomic.Int64 // when the playlist was last asked for with a picture already there
	yielded atomic.Bool  // the limits on streams no longer count this viewer
	reserve func() error // counts the viewer again; guarded by the session's lock
}

// pausedLocked reports a viewer that may have paused its playback.
// Caller holds ss.mu.
func (s *Service) pausedLocked(ss *session, now time.Time) bool {
	if ss.recorder != nil || !ss.ready || ss.closed || !ss.mediaStarted || ss.catchUp != nil {
		return false
	}
	if now.Sub(time.Unix(0, ss.paused.asked.Load())) <= viewerIdle {
		return true
	}
	// Some players send nothing at all while paused. Keep the same play
	// reachable during a silent pause after it delivered media.
	return ss.firstMediaDelivered && ss.caps.MultiviewGroup == "" && ss.signs.left.Load() == 0 &&
		(ss.owned != nil || ss.broadcast != nil) && now.Sub(ss.last) <= core.PausedSessionRetention
}

// takePlaceBack counts a viewer who plays on. When the place has gone to
// somebody else meanwhile, the channel ends.
func (s *Service) takePlaceBack(ss *session) bool {
	limiter, ok := s.o.Playback.(channelLimiter)
	if !ok {
		return true
	}
	ss.mu.Lock()
	reserve, reserved := ss.paused.reserve, ss.reserved
	ss.mu.Unlock()
	if reserve == nil || reserved {
		return true
	}
	if err := reserve(); err != nil {
		if d, ok := limiter.(interface{ Draining() bool }); ok && d.Draining() {
			return true // before a restart it takes nobody new, and ends nobody
		}
		s.sessionLog(ss).Info("paused live session ended", "reason", "its place is taken", "error", err)
		s.endPaused(ss)
		return false
	}
	ss.mu.Lock()
	closed := ss.closed
	ss.reserved = !closed
	ss.mu.Unlock()
	if closed {
		ss.endGroup(limiter)
	}
	return !closed
}

func (s *Service) endPaused(ss *session) {
	s.mu.Lock()
	if s.sessions[ss.info.ID] == ss {
		delete(s.sessions, ss.info.ID)
	}
	s.mu.Unlock()
	ss.closeExpired(s)
	if s.o.SessionExpired != nil {
		s.o.SessionExpired(ss.info.ID)
	}
	s.notifySessionsChanged()
}

// endLongestPaused ends the channel that has been paused longest of those n could come from,
// or whose app is gone, or, if silent, the one whose provider has brought no picture for
// iptvStartMax longest. While somebody else watches the same channel its end would free
// nothing. A press that was given up meanwhile ends none.
func (s *Service) endLongestPaused(ctx context.Context, n need, silent bool) bool {
	now := s.clockNow()
	type pause struct {
		ss    *session
		since time.Time
	}
	var paused []pause
	watched := map[string]bool{}
	s.mu.Lock()
	for _, ss := range s.sessions {
		if !ss.mu.TryLock() {
			watched[ss.info.Channel.ID] = true // it is starting or stopping
			continue
		}
		var may bool
		if n.gone {
			may = s.silentLocked(ss, now)
		} else if silent {
			may = ss.recorder == nil && ss.owned != nil && ss.info.Channel.ID != n.channel && ss.owned.tl.silentFor() >= iptvStartMax
		} else {
			may = ss.recorder == nil && (s.goneLocked(ss, now) || s.pausedLocked(ss, now) && s.sessionLivenessLocked(ss, now).Expired)
		}
		if !may {
			watched[ss.info.Channel.ID] = true
		} else if n.hasLocked(ss) {
			paused = append(paused, pause{ss, ss.last})
		}
		ss.mu.Unlock()
	}
	var longest *session
	var since time.Time
	for _, p := range paused {
		if !watched[p.ss.info.Channel.ID] && (longest == nil || p.since.Before(since)) {
			longest, since = p.ss, p.since
		}
	}
	var ended []*session // all who have paused this channel: they share what it holds
	for _, p := range paused {
		if longest != nil && p.ss.info.Channel.ID == longest.info.Channel.ID {
			if ss := s.takeLocked(ctx, p.ss.info.ID); ss != nil {
				ended = append(ended, ss)
			}
		}
	}
	s.mu.Unlock()
	for _, ss := range ended {
		s.sessionLog(ss).Info("paused live session ended", "reason", "its place is needed", "silent", silent, "paused", now.Sub(since).Round(time.Second))
		patienceOf(ctx).ends(ctx, func() { s.endPaused(ss) })
	}
	return len(ended) > 0
}

// providerWanted reports a viewer who waits for a connection of this account.
func (s *Service) providerWanted(account string) bool {
	return s.inputRelay.taps.wanted(account)
}

func (ss *session) providerAccountLocked() string {
	if serving := ss.servingProviderLocked(); serving != nil && serving.active.loginKey.source != "" {
		return serving.active.loginKey.source
	}
	return providerSourceID(ss.info.Channel, ss.inputSource)
}

func (ss *session) holdsAccountLocked(account string) bool {
	if serving := ss.servingProviderLocked(); serving != nil && serving.active.loginKey.source == account {
		return true
	}
	return providerSourceID(ss.info.Channel, ss.inputSource) == account
}
