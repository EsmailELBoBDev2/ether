package sessions

import (
	"context"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend"
)

// KeepAlive is activity only: it does not report progress, persist a timeline,
// prepare a missing source, or cancel a client's pending stop.
func (b *Broker) KeepAlive(ctx context.Context, a frontend.SessionAccess, id string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	// Trailer grants are broker sessions without a playback-manager source.
	// Check their bound viewer and device without extending the grant lifetime.
	if handled, err := b.previewControl(ctx, a, id, false); handled {
		return err
	}
	activity, ok := b.deps.Playback.(interface{ KeepAlive(string) bool })
	if !ok {
		return core.ErrNotAvailable
	}
	// A liveness request must never restore a missing binding.
	s, v, err := b.accessSessionBinding(ctx, a, id, true, false)
	if err != nil {
		return err
	}
	if !b.currentMediaPolicy(ctx, v, s) {
		return core.ErrUnauthorized
	}
	// Live sessions have their own backend lifecycle, not a playback source.
	if s.live {
		if s.multiviewGroup != "" {
			b.mu.Lock()
			b.touchMultiviewLocked(s.multiviewGroup, b.deps.Now())
			b.mu.Unlock()
		}
		return core.ErrNotAvailable
	}
	if !activity.KeepAlive(s.playID) {
		return core.ErrNotFound
	}
	return nil
}

// prerollBinding is a local lookup for a session already authorized by the
// mounted frontend. Keepalives never restore a binding or perform admission.
func (s surface) prerollBinding(a frontend.SessionAccess, item frontend.RatingKey, id string) (string, frontend.StreamFormat) {
	if a.Viewer == nil || a.Protocol != s.protocol || a.Device.ID == "" {
		return "", ""
	}
	s.broker.mu.Lock()
	defer s.broker.mu.Unlock()
	entry := s.broker.sessions[id]
	if entry == nil || entry.public.ViewerID != a.Viewer.ID || entry.public.Device.ID != a.Device.ID ||
		entry.public.Protocol != a.Protocol || entry.public.Item != item || entry.outgoing {
		return "", ""
	}
	return entry.playID, entry.format
}

func (s surface) KeepPrerollAlive(a frontend.SessionAccess, item frontend.RatingKey, id string, opened bool) {
	if a.Viewer == nil || a.Protocol != s.protocol || a.Device.ID == "" || id == "" {
		return
	}
	playID := id
	if opened {
		playID, _ = s.prerollBinding(a, item, id)
	} else {
		ps, ok := s.broker.deps.Playback.Session(playID)
		if !ok || ps == nil || ps.UserID != a.Viewer.ID || ps.Key != item || ps.Client.Protocol != string(a.Protocol) {
			return
		}
	}
	playback, ok := s.broker.deps.Playback.(interface{ KeepPrerollAlive(string) bool })
	if playID == "" || !ok || !playback.KeepPrerollAlive(playID) {
		return
	}
	if opened {
		if hs, ok := s.broker.transcodeSession(id); ok && hs != nil {
			if activity, ok := hs.(interface{ Touch() }); ok {
				activity.Touch()
			}
		}
	}
}

func (s surface) PrerollSessionReady(a frontend.SessionAccess, item frontend.RatingKey, id string) bool {
	playID, format := s.prerollBinding(a, item, id)
	if playID == "" {
		return false
	}
	if ps, ok := s.broker.deps.Playback.Session(playID); !ok || ps == nil || ps.Liveness == core.SessionLivenessStopped {
		return false
	}
	if format == frontend.StreamHLS || format == frontend.StreamHTTP {
		hs, ok := s.broker.transcodeSession(id)
		return ok && hs != nil
	}
	return format == frontend.StreamDirect
}
