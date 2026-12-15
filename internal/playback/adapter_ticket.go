package playback

import (
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

// TrackRawAdapterDelivery joins raw responses for the same ticket variant.
// The handler owns the reader and its lifetime. This session only tracks delivery
// and client progress, so it does not reserve a source or change byte serving.
func (m *Manager) TrackRawAdapterDelivery(viewer *core.Viewer, title *core.Title, caps core.ClientCaps, duration time.Duration) (write func(int), done func()) {
	now := m.now()
	id := identity{userID: viewer.ID, clientID: caps.ClientID, key: title.Key, surface: m.playbackSurface(string(caps.Protocol))}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil, nil
	}
	s := m.byIdent[id]
	created := s == nil
	if created {
		s = newSession(randomID(16), id, viewer, caps, title, "", now)
		s.decision = core.DecisionDirectPlay
		s.decisionAudioCopy = true
		s.openedAt = now
		s.rawTicketDuration = duration
		s.registered = true
		m.sessions[s.id], m.byIdent[id] = s, s
	}
	s.activeReads.Add(1)
	m.mu.Unlock()
	if created {
		m.emitEvent("start", s, nil)
		m.reg.poke()
	}
	return func(n int) { s.recordMediaBytes(n, m.now()) }, func() {
		s.activeReads.Add(-1)
		m.reg.poke()
	}
}
