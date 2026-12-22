package livetv

import (
	"context"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/transcode"
)

// SessionWithQuality is Session for an app that names the viewer's quality only
// after the tune, as Plex does. The choice stays with the session: later requests
// without one, and rejoins, keep it.
func (s *Service) SessionWithQuality(ctx context.Context, id string, u *core.User, quality frontend.LiveTVPlaybackQuality) (SessionInfo, error) {
	ss, err := s.getSession(ctx, id, u)
	if err != nil {
		return SessionInfo{}, err
	}
	if kbps := qualityKbps(quality); kbps > 0 {
		s.limitSession(ctx, ss, kbps)
	}
	return s.Session(ctx, id, u)
}

// qualityKbps is the bitrate of a quality menu's choice. Its size belongs to the
// choice, not to the screen, so with a bitrate it adds nothing.
func qualityKbps(q frontend.LiveTVPlaybackQuality) int {
	switch {
	case q.MaxBitrateKbps > 0:
		return q.MaxBitrateKbps
	case q.MaxHeight <= 0 || q.MaxHeight >= 1080:
		return 0
	case q.MaxHeight >= 720:
		return 4000
	case q.MaxHeight > 480:
		return 2000
	}
	return 1000
}

// limitSession applies a late bitrate limit to a channel in shared pictures. It
// never waits for media, restarts the source or refuses the viewer.
func (s *Service) limitSession(ctx context.Context, ss *session, kbps int) {
	ss.prepareMu.Lock()
	defer ss.prepareMu.Unlock()
	ss.mu.Lock()
	if !ss.lateQuality {
		ss.lateQuality, ss.tuneKbps = true, ss.caps.MaxBitrateKbps
	}
	if ss.tuneKbps > 0 {
		kbps = min(kbps, ss.tuneKbps)
	}
	lease := ss.broadcast
	if ss.closed || lease == nil || !lease.broadcast.shared() || ss.caps.MaxBitrateKbps == kbps {
		ss.mu.Unlock()
		return
	}
	ss.caps.MaxBitrateKbps = kbps
	caps, c, user := ss.caps, ss.info.Channel, ss.user
	ss.mu.Unlock()

	b := lease.broadcast
	step := b.ladder.step(caps)
	if lease.limitTo(kbps, step) {
		s.logViewerLimit(ss, kbps, step)
		return
	}
	key, running := s.broadcasts.keyOf(b)
	runner, ok := s.transcoder().(transcode.ContinuousRunner)
	if running && ok {
		next, info, err := s.launchBroadcast(ctx, ss, broadcastLaunch{channel: c, user: user, caps: caps, key: key, runner: runner, format: b.format, outputHeight: step.height, bitrate: step.kbps, picture: b.picture, late: true})
		if err == nil {
			ss.mu.Lock()
			if ss.closed || ss.broadcast != lease {
				ss.mu.Unlock()
				next.close()
				return
			}
			ss.broadcast, ss.info.MediaInfo = next, &info
			if !ss.firstMediaDelivered {
				// Nothing was seen of the first picture. Start with this one.
				ss.delivery.reset()
			}
			ss.mu.Unlock()
			lease.close()
			s.logViewerLimit(ss, kbps, step)
			return
		}
		s.sessionLog(ss).Info("live viewer quality has no picture of its own", "limit_kbps", kbps, "reason", err)
	}
	lease.limitTo(kbps, pictureStep{})
}

func (s *Service) logViewerLimit(ss *session, kbps int, step pictureStep) {
	s.sessionLog(ss).Info("live viewer limit applied", "limit_kbps", kbps, "picture_height", step.height, "picture_kbps", step.kbps)
}

// limitTo changes the viewer's limit where they are, if step is that picture. For
// the zero step it applies whatever the picture, unless other viewers would get
// less than full is ever lowered to.
func (l *broadcastLease) limitTo(kbps int, step pictureStep) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	b := l.broadcast
	b.mu.Lock()
	defer b.mu.Unlock()
	r := b.renditions[l.rendition]
	if l.closed || r == nil || l.attached != nil && l.attached != r {
		return false
	}
	if step != (pictureStep{}) && (step.height != r.own.height || step.kbps != r.own.kbps) || step == (pictureStep{}) && r.viewers > 1 && kbps < lastShareKbps {
		return false
	}
	b.unlimitLocked(r, l.limit)
	l.limit, l.fromSet = kbps, kbps >= r.own.kbps // decided again for a viewer who has seen nothing
	b.limitLocked(r, kbps)
	b.updateExtraLocked()
	return true
}

func (t *broadcastTimeline) reset() {
	t.mu.Lock()
	defer t.mu.Unlock()
	for len(t.spans) > 0 {
		t.dropLocked()
	}
	t.opened, t.epoch, t.cutoff = 0, time.Time{}, time.Time{}
}
