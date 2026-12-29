package livetv

import (
	"context"
	"net/http"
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
	manifest  string
	listed    int64 // one past the highest piece in the last delivered playlist
	fetched   int64 // one past the highest piece successfully delivered
	shift     int64 // offset of the current owned timeline's public numbers
	disc      int64
	discShift int64
	previous  map[int64]ownedSegment
	resumeCut int64
}

type parkedLive struct {
	at        time.Time
	released  chan struct{}
	broadcast bool
	polling   bool
	next      int64
	disc      int64
	prior     map[int64]ownedSegment
	// One resume runs at a time. The session lock guards these fields.
	resuming *resumeLive
}

type resumeLive struct {
	done chan struct{}
	err  error
}

const pausedOutputIdle = 2 * time.Minute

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

func (ss *session) noteFetched(n int64) {
	ss.mu.Lock()
	ss.paused.fetched = max(ss.paused.fetched, n+1)
	if ss.paused.previous != nil && n >= ss.paused.shift {
		ss.paused.previous = nil
	}
	ss.mu.Unlock()
}

// An old piece from a silent play is gone. Redirect to a numbered piece in
// the new window so a cached old address never stands for different bytes.
func (ss *session) redirectLivePiece(w http.ResponseWriter, r *http.Request, n int64, ext string) {
	to := "/livetv/sessions/" + ss.info.ID + "/0/relay/" + strconv.FormatInt(n, 10) + "." + ext
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, withAuth(to, ss.streamGrant), http.StatusTemporaryRedirect)
}

// pausedLocked reports a viewer whose player polls without taking media.
// Caller holds ss.mu.
func (s *Service) pausedLocked(ss *session, now time.Time) bool {
	return ss.paused.parked.Load() == nil && ss.recorder == nil && ss.ready && !ss.closed &&
		ss.mediaStarted && ss.catchUp == nil && now.Sub(time.Unix(0, ss.paused.asked.Load())) <= viewerIdle
}

// noteManifest remembers the actual window the player received. A moving
// encoder alone cannot tell us whether the player has a piece it can ask for.
func (ss *session) noteManifest(body string) {
	if !strings.HasPrefix(body, "#EXTM3U") {
		return
	}
	var listed, disc int64
	for line := range strings.Lines(body) {
		line = strings.TrimSpace(line)
		if base, ok := strings.CutPrefix(line, "#EXT-X-DISCONTINUITY-SEQUENCE:"); ok {
			disc, _ = strconv.ParseInt(base, 10, 64)
		} else if line == "#EXT-X-DISCONTINUITY" {
			disc++
		}
		if strings.HasPrefix(line, "#") {
			continue
		}
		if _, part, ok := strings.Cut(line, "relay/"); ok {
			if n, err := strconv.ParseInt(strings.SplitN(part, ".", 2)[0], 10, 64); err == nil {
				listed = max(listed, n+1)
			}
		}
	}
	ss.mu.Lock()
	if ss.paused.parked.Load() == nil && listed != 0 {
		ss.paused.manifest, ss.paused.listed, ss.paused.disc = body, listed, disc
	}
	ss.mu.Unlock()
}

// idleViewerLocked returns work to do after releasing the registry and
// session locks. A parked play has an address but holds no viewer reservation.
func (s *Service) idleViewerLocked(ss *session, now time.Time, expired bool) (bool, func()) {
	p := &ss.paused
	if keep := p.parked.Load(); keep != nil {
		return now.Sub(keep.at) >= core.PausedSessionRetention && ss.pendingDeliveries.Load() == 0, nil
	}
	polling := s.pausedLocked(ss, now)
	converted := ss.broadcast != nil
	if ss.owned != nil && ss.owned.relay != nil {
		relay := ss.owned.relay
		relay.mu.Lock()
		converted = !relay.dec.VideoCopy || !relay.dec.AudioCopy
		relay.mu.Unlock()
	}
	mayPark := ss.firstMediaDelivered && p.manifest != "" && !ss.closed && ss.recorder == nil &&
		ss.catchUp == nil && ss.caps.MultiviewGroup == "" && ss.signs.left.Load() == 0 &&
		ss.activeReads.Load() == 0 && ss.pendingDeliveries.Load() == 0 && ss.rejoinDone == nil &&
		(ss.broadcast != nil || ss.owned != nil)
	if mayPark && !polling && expired {
		return false, s.parkViewerLocked(ss, now, false, nil)
	}
	if mayPark && polling && converted && now.Sub(ss.lastControl) > viewerIdle &&
		now.Sub(ss.last) >= pausedOutputIdle && p.listed > p.fetched {
		prior, usable := ss.unreadOwnedPiecesLocked()
		if usable {
			return false, s.parkViewerLocked(ss, now, true, prior)
		}
	}
	if expired && polling && !s.providerWanted(ss.providerAccountLocked()) {
		if !p.yielded.Swap(true) && ss.reserved {
			ss.reserved = false
			return false, func() { s.releasePausedPlace(ss) }
		}
		return false, nil
	}
	return expired, nil
}

// The owned producer's disk store is closed with the producer. Keep only the
// referenced live suffix when it is already in memory and needs no init or key.
// Broadcast spans use the segment index's existing disk retention.
func (ss *session) unreadOwnedPiecesLocked() (map[int64]ownedSegment, bool) {
	if ss.broadcast != nil {
		return nil, true
	}
	t, p := ss.owned.tl, &ss.paused
	t.mu.Lock()
	defer t.mu.Unlock()
	if p.listed-p.fetched > int64(t.liveSegmentCountLocked()) {
		return nil, false
	}
	pieces := make(map[int64]ownedSegment)
	for n := p.fetched; n < p.listed; n++ {
		seg := t.segmentLocked(n - p.shift)
		if seg == nil || seg.data == nil || seg.mapRes != "" || seg.key.res != "" {
			return nil, false
		}
		pieces[n] = *seg
	}
	return pieces, len(pieces) != 0
}

func (s *Service) releasePausedPlace(ss *session) {
	if limiter, ok := s.o.Playback.(channelLimiter); ok {
		ss.endGroup(limiter)
	}
}

// Caller holds the session lock.
func (s *Service) parkViewerLocked(ss *session, now time.Time, polling bool, prior map[int64]ownedSegment) func() {
	p := &ss.paused
	broadcast, owned, reserved := ss.broadcast, ss.owned, ss.reserved
	keep := &parkedLive{at: now, released: make(chan struct{}), broadcast: broadcast != nil, polling: polling,
		next: max(p.listed, p.fetched), disc: p.disc, prior: prior}
	p.parked.Store(keep)
	p.yielded.Store(true)
	ss.reserved = false
	p.previous = nil
	// Keep the closed broadcast lease as a descriptor. It lets a polling
	// player read an already-listed init and preserves the normal rejoin path.
	ss.publishOwnedLocked(nil)
	if !polling {
		p.manifest = ""
	}
	return func() {
		defer close(keep.released)
		if reserved {
			s.releasePausedPlace(ss)
		}
		if !polling && broadcast != nil {
			keep.next = max(keep.next, ss.delivery.releaseForPause())
		}
		if broadcast != nil {
			broadcast.close()
			if !broadcast.broadcast.providerBacked && broadcast.registry != nil {
				broadcast.registry.discardCold(broadcast.broadcast)
			}
		}
		owned.close()
		s.revokeInput(ss)
	}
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
	ctx, cancel := context.WithTimeout(ctx, iptvStartMax)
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
	if limit > 0 && s.activeStreamCountLocked(u.ID, "", caps.ClientID, films, nil) >= limit {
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
	if keep.broadcast && !keep.polling {
		s.followOutput(ss, nil)
		ss.delivery.numberAfterPause(keep.next)
	}
	ss.mu.Lock()
	if ss.closed {
		ss.mu.Unlock()
		return core.ErrNotFound
	}
	if !keep.broadcast && ss.owned != nil {
		ss.paused.previous = keep.prior
		ss.paused.shift = keep.next
		ss.paused.discShift = keep.disc + 1
	}
	ss.paused.resumeCut = keep.next
	ss.last = s.clockNow() // give the reopened viewer time for its next piece
	ss.paused.asked.Store(0)
	ss.paused.parked.Store(nil)
	ss.mu.Unlock()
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
	if serving := ss.servingProviderLocked(); serving != nil && serving.active.loginKey.source == account {
		return true
	}
	return providerSourceID(ss.info.Channel, ss.inputSource) == account
}
