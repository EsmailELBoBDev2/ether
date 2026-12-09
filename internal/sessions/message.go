package sessions

import (
	"context"

	"github.com/braedonsaunders/ether/internal/frontend"
)

// MaxSessionMessage bounds a message shown on a player, the same bound
// Command applies to CommandMessage.
const MaxSessionMessage = 4096

// MessagePlayback shows text on every local broker session fed by the
// playback source playID (the ID owner Activity lists), or whose own
// session ID is playID. It publishes the same SessionCommand a remote
// control CommandMessage does: Jellyfin and Emby show it as DisplayMessage,
// Silo as display_message. Plex has no way to show it. actorID is the
// viewer sending it (the owner from the console); 0 sends it as the
// session's own viewer, as the server's limit warnings do. It returns the
// sessions it reached.
func (b *Broker) MessagePlayback(ctx context.Context, playID string, actorID int64, text string) []frontend.Session {
	if b == nil || b.deps.Events == nil || playID == "" || text == "" || len(text) > MaxSessionMessage {
		return nil
	}
	b.mu.Lock()
	var targets []frontend.Session
	for _, s := range b.sessions {
		if s.playID == playID || s.public.ID == playID {
			targets = append(targets, s.public)
		}
	}
	b.mu.Unlock()
	for _, target := range targets {
		actor := actorID
		if actor <= 0 {
			actor = target.ViewerID
		}
		cmd := frontend.Command{Kind: frontend.CommandMessage, Message: text}
		b.publish(ctx, frontend.Event{Type: "SessionCommand", ViewerID: target.ViewerID, ActorViewerID: actor, SessionID: target.ID, TargetProtocol: target.Protocol, TargetDeviceID: target.Device.ID, Command: &cmd})
	}
	return targets
}
