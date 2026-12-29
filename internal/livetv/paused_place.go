package livetv

import (
	"context"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/mediacheck"
)

// pausedPlace tracks the viewer's most recent playlist and the public play
// address that can outlive the provider connection and encoder.
type pausedPlace struct {
	asked   atomic.Int64 // when the playlist was last asked for with a picture already there
	yielded atomic.Bool  // the limits on streams no longer count this viewer
	reserve func() error // counts the viewer again; guarded by the session's lock
	parked  atomic.Pointer[parkedLive]
	// The following fields are guarded by the session lock.
	hls       bool
	shift     int64 // offset of the current owned timeline's public numbers
	discShift int64
	resumeCut int64
	oldInit   string
}

type parkedLive struct {
	expires   time.Time
	stopped   bool // only the frontend may wake a play that reported stopped
	released  chan struct{}
	broadcast bool
	next      int64
	disc      int64
	// One resume runs at a time. The session lock guards these fields.
	resuming *resumeLive
}

const stoppedLiveRetention = time.Minute

type resumeLive struct {
	done chan struct{}
	err  error
}

// Parked plays retain a public address without holding an output or viewer slot.
func (ss *session) parked() bool { return ss.paused.parked.Load() != nil }

func (ss *session) parkExpired(keep *parkedLive, now time.Time) bool {
	expires := keep.expires
	if !keep.stopped {
		if heard := ss.heard.Load(); heard != nil {
			expires = maxTime(expires, heard.Add(core.PausedSessionRetention))
		}
	}
	return !now.Before(expires)
}

// activeSessionCountLocked excludes addresses that keep no resources.
// The caller holds the service lock.
func (s *Service) activeSessionCountLocked() (count int) {
	for _, ss := range s.sessions {
		if !ss.parked() {
			count++
		}
	}
	return count
}

func shiftPlaylistNumber(body, tag string, shift int64) string {
	if shift == 0 {
		return body
	}
	before, rest, ok := strings.Cut(body, tag)
	if !ok {
		return body
	}
	first, rest, _ := strings.Cut(rest, "\n")
	number, err := strconv.ParseInt(first, 10, 64)
	if err != nil {
		return body
	}
	return before + tag + strconv.FormatInt(number+shift, 10) + "\n" + rest
}

// pausedLocked reports a viewer whose player polls without taking media.
// Caller holds ss.mu.
func (s *Service) pausedLocked(ss *session, now time.Time) bool {
	return ss.paused.parked.Load() == nil && ss.recorder == nil && ss.ready && !ss.closed &&
		ss.mediaStarted && ss.catchUp == nil && now.Sub(time.Unix(0, ss.paused.asked.Load())) <= viewerIdle
}

// idleViewerLocked keeps a delivered HLS address after the ordinary idle
// deadline. The returned work releases the output outside the registry lock.
func (s *Service) idleViewerLocked(ss *session, now time.Time, expired bool) (bool, func()) {
	p := &ss.paused
	if keep := p.parked.Load(); keep != nil {
		return ss.parkExpired(keep, now) && ss.pendingDeliveries.Load() == 0, nil
	}
	if !expired {
		return false, nil
	}
	if s.pausedLocked(ss, now) && !s.providerWanted(ss.providerAccountLocked()) {
		if !p.yielded.Swap(true) && ss.reserved {
			ss.reserved = false
			return false, func() { s.releasePausedPlace(ss) }
		}
		return false, nil
	}
	if !s.pausedLocked(ss, now) && ss.firstMediaDelivered && p.hls && !ss.closed && ss.recorder == nil &&
		ss.catchUp == nil && ss.caps.MultiviewGroup == "" && ss.signs.left.Load() == 0 &&
		ss.activeReads.Load() == 0 && ss.pendingDeliveries.Load() == 0 && ss.rejoinDone == nil &&
		(ss.broadcast != nil || ss.owned != nil) {
		return false, s.parkViewerLocked(ss, &parkedLive{expires: now.Add(core.PausedSessionRetention)})
	}
	return true, nil
}

func (s *Service) releasePausedPlace(ss *session) {
	if limiter, ok := s.o.Playback.(channelLimiter); ok {
		ss.endGroup(limiter)
	}
}

// Caller holds the session lock.
func (s *Service) parkViewerLocked(ss *session, keep *parkedLive) func() {
	p := &ss.paused
	broadcast, owned, reserved := ss.broadcast, ss.owned, ss.reserved
	keep.released, keep.broadcast = make(chan struct{}), broadcast != nil
	if owned != nil {
		owned.tl.mu.Lock()
		p.oldInit = owned.tl.mapRes
		keep.next = p.shift + owned.tl.nextSeq
		keep.disc = p.discShift + owned.tl.discSeq + 1
		for _, seg := range owned.tl.window {
			if seg.disc {
				keep.disc++
			}
		}
		owned.tl.mu.Unlock()
	}
	p.parked.Store(keep)
	p.yielded.Store(true)
	ss.reserved = false
	ss.broadcast = nil
	ss.publishOwnedLocked(nil)
	return func() {
		defer close(keep.released)
		if reserved {
			s.releasePausedPlace(ss)
		}
		if broadcast != nil {
			keep.next = ss.delivery.releaseForPause()
			broadcast.close()
			if !broadcast.broadcast.providerBacked && broadcast.registry != nil {
				broadcast.registry.discardCold(broadcast.broadcast)
			}
		}
		owned.close()
		s.revokeInput(ss)
		s.onChannelSessionClosed(ss.info.Channel.ID)
		s.endPersonal(ss.info.Channel, ss.info.UserID)
	}
}

// ParkStoppedLive releases an HLS play after a stopped report while allowing
// its frontend to recognise a continuing player for a short time. A normal
// Stop ends both the playback and the retained address.
func (s *Service) ParkStoppedLive(ctx context.Context, id string, u *core.User) error {
	ss, err := s.getSession(ctx, id, u)
	if err != nil {
		return err
	}
	s.mu.Lock()
	if s.sessions[id] != ss || !ss.mu.TryLock() {
		s.mu.Unlock()
		return core.ErrNotAvailable
	}
	if keep := ss.paused.parked.Load(); keep != nil {
		ss.mu.Unlock()
		s.mu.Unlock()
		if keep.stopped {
			return nil
		}
		return core.ErrNotAvailable
	}
	if ss.closed || !ss.ready || !ss.paused.hls || ss.recorder != nil || ss.catchUp != nil ||
		ss.caps.MultiviewGroup != "" || ss.activeReads.Load() != 0 || ss.rejoinDone != nil ||
		(ss.broadcast == nil && ss.owned == nil) {
		ss.mu.Unlock()
		s.mu.Unlock()
		return core.ErrNotAvailable
	}
	release := s.parkViewerLocked(ss, &parkedLive{expires: s.clockNow().Add(stoppedLiveRetention), stopped: true})
	ss.mu.Unlock()
	s.mu.Unlock()
	release()
	s.notifySessionsChanged()
	return nil
}

// ResumeStoppedLive is called by the frontend once it has confirmed that a
// player which reported stopped is still trying to play.
func (s *Service) ResumeStoppedLive(ctx context.Context, id string, u *core.User) error {
	ss, err := s.getSession(ctx, id, u)
	if err != nil {
		return err
	}
	if keep := ss.paused.parked.Load(); keep != nil && keep.stopped {
		return s.resumePaused(ctx, ss, keep)
	}
	return nil
}

// releaseForPause drops the finished media of a silent viewer. The next
// encoder keeps the public numbering moving forward.
func (t *broadcastTimeline) releaseForPause() int64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	var next int64
	if tail := t.currentLocked(); tail != nil {
		next = tail.last + tail.shift + 1
	}
	for len(t.spans) > 0 {
		t.dropLocked()
	}
	return next
}

func (t *broadcastTimeline) numberAfterPause(next int64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.spans) > 0 {
		shift := max(int64(0), next-t.spans[0].first-t.spans[0].shift)
		for _, span := range t.spans {
			span.shift += shift
		}
	}
}

func (s *Service) resumePaused(ctx context.Context, ss *session, keep *parkedLive) error {
	if ss.parkExpired(keep, s.clockNow()) {
		return core.ErrNotFound
	}
	select {
	case <-keep.released:
	case <-ctx.Done():
		return ctx.Err()
	}
	ss.mu.Lock()
	if ss.closed {
		ss.mu.Unlock()
		return core.ErrNotFound
	}
	if ss.paused.parked.Load() != keep {
		ss.mu.Unlock()
		return nil
	}
	if opening := keep.resuming; opening != nil {
		ss.mu.Unlock()
		select {
		case <-opening.done:
			return opening.err
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	opening := &resumeLive{done: make(chan struct{})}
	keep.resuming = opening
	ss.mu.Unlock()
	opening.err = s.openPaused(ctx, ss, keep)
	ss.mu.Lock()
	keep.resuming = nil
	close(opening.done)
	ss.mu.Unlock()
	return opening.err
}

func (s *Service) openPaused(ctx context.Context, ss *session, keep *parkedLive) error {
	ctx, unbind := ss.bindContext(ctx)
	defer unbind()
	ctx, cancel := context.WithTimeout(ctx, longestTune)
	defer cancel()
	ctx, workDone, err := s.admitWork(ctx)
	if err != nil {
		return err
	}
	defer workDone()
	ss.mu.Lock()
	u, caps, ephemeral, reserve := ss.user, ss.caps, ss.ephemeral, ss.paused.reserve
	ss.mu.Unlock()
	if s.o.ConfirmAdmission != nil {
		current, err := s.o.ConfirmAdmission(ctx, &u, mediacheck.Remote(ctx, caps.Remote), s.clockNow())
		if err != nil {
			return err
		}
		u = *current
	}
	if !ephemeral {
		view, err := s.mayWatch(ctx, ss, &u)
		if err != nil {
			return err
		}
		ctx = context.WithValue(ctx, channelPINKey{}, ss.channelPIN)
		ctx = contextWithOwnerGroupIndex(ctx, view.groups)
	}
	var films []*core.PlaySession
	if s.o.Playback != nil {
		films = s.o.Playback.Sessions()
	}
	s.mu.Lock()
	if s.sessions[ss.info.ID] != ss {
		s.mu.Unlock()
		return core.ErrNotFound
	}
	limit := u.StreamLimit
	if s.o.StreamLimit != nil {
		limit = s.o.StreamLimit(&u)
	}
	press := deviceSwitch{s: s, id: ss.info.ID, userID: u.ID, caps: caps}
	if limit > 0 && s.activeStreamCountLocked(u.ID, "", caps.ClientID, films, nil) >= limit ||
		caps.AppLimit > 0 && press.appStreamsLocked(films) >= caps.AppLimit {
		s.mu.Unlock()
		return core.ErrStreamLimit
	}
	ss.paused.yielded.Store(false) // count the opening alongside other starts
	s.mu.Unlock()
	success := false
	defer func() {
		if !success {
			ss.mu.Lock()
			reserved := ss.reserved
			ss.reserved = false
			ss.paused.yielded.Store(true)
			ss.mu.Unlock()
			if reserved {
				s.releasePausedPlace(ss)
			}
		}
	}()
	if limiter, ok := s.o.Playback.(channelLimiter); ok && reserve != nil {
		if err := ss.takeShare(limiter)(); err != nil {
			return err
		}
	}
	ss.mu.Lock()
	ss.user = u
	ss.tuneStartedAt = s.clockNow()
	ss.mu.Unlock()
	err = s.startWithEncoder(ctx, func() error {
		return s.startWhenOpen(ctx, ss, func() error {
			if keep.broadcast {
				ss.prepareMu.Lock()
				defer ss.prepareMu.Unlock()
				return s.startBroadcast(ctx, ss)
			}
			return s.startIPTVSession(ctx, ss, nil)
		})
	})
	if err != nil {
		return err
	}
	if keep.broadcast {
		s.followOutput(ss, nil)
		ss.delivery.numberAfterPause(keep.next)
	}
	ss.mu.Lock()
	if ss.closed {
		ss.mu.Unlock()
		return core.ErrNotFound
	}
	if !keep.broadcast && ss.owned != nil {
		ss.paused.shift = keep.next
		ss.paused.discShift = keep.disc
	}
	ss.paused.resumeCut = keep.next
	ss.last = s.clockNow() // give the reopened viewer time for its next piece
	ss.paused.asked.Store(0)
	ss.paused.parked.Store(nil)
	ss.mu.Unlock()
	s.mu.Lock()
	if s.sessions[ss.info.ID] == ss {
		s.noteWatchedLocked(ss.info.Channel.ID)
	}
	s.mu.Unlock()
	success = true
	s.notifySessionsChanged()
	return nil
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
		if ss.paused.parked.Load() != nil {
			continue
		}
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
	if ss.parked() {
		return false
	}
	if serving := ss.servingProviderLocked(); serving != nil && serving.active.loginKey.source == account {
		return true
	}
	return providerSourceID(ss.info.Channel, ss.inputSource) == account
}
