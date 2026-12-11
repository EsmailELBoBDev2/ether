package transcode

import (
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

// ActiveMediaSessions snapshots local encoders with recent client media demand.
// Playlist polls and encoder creation do not update the media clock.
func (m *Manager) ActiveMediaSessions() []*core.PlaySession {
	m.mu.Lock()
	hls := make([]*Session, 0, len(m.sessions))
	for _, s := range m.sessions {
		hls = append(hls, s)
	}
	progressive := make([]*httpSession, 0, len(m.httpSessions))
	for _, s := range m.httpSessions {
		progressive = append(progressive, s)
	}
	m.mu.Unlock()

	now := m.now()
	out := make([]*core.PlaySession, 0, len(hls)+len(progressive))
	for _, s := range hls {
		last := s.LastMediaAccess()
		if s.resumeChild || s.stoppedAt.Load() != 0 || s.pausedAt.Load() != 0 ||
			!recentMedia(last, now, core.PlayingEvidenceWindowHLS) {
			continue
		}
		row := &core.PlaySession{ID: s.ID(), StartedAt: s.created, LastActive: last, Liveness: core.SessionLivenessPlaying}
		if e := s.EncoderStatus(); e != nil {
			row.Encoder, row.Decision = e, e.Decision.Kind
			row.DecisionVideoCopy, row.DecisionAudioCopy = e.Decision.VideoCopy, e.Decision.AudioCopy
		}
		out = append(out, row)
	}
	for _, s := range progressive {
		last := s.LastMediaAccess()
		if !recentMedia(last, now, core.PlayingEvidenceWindowDirect) || s.Closed() {
			continue
		}
		s.mu.Lock()
		req := s.req
		s.mu.Unlock()
		out = append(out, &core.PlaySession{
			ID: s.ID(), Username: req.EncoderViewer, LastActive: last, Liveness: core.SessionLivenessPlaying,
			Decision: req.Decision.Kind, DecisionVideoCopy: req.Decision.VideoCopy, DecisionAudioCopy: req.Decision.AudioCopy,
		})
	}
	return out
}

func recentMedia(last, now time.Time, window time.Duration) bool {
	return !last.IsZero() && now.Sub(last) <= window
}
