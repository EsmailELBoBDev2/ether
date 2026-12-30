package app

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/braedonsaunders/ether/internal/cluster"
	"github.com/braedonsaunders/ether/internal/livetv"
)

// Older full servers race for the lease. Giving them a head start would
// make placement worse, so wait until all live recorders participate.
func placeRecordings(nodes []cluster.Node) bool {
	card := false
	servers := 0
	for _, n := range nodes {
		if n.Live && n.Caps.Roles.FullServer() {
			servers++
			if n.Caps.LiveTVRecorder == "" {
				return false
			}
			card = card || liveCard(n)
		}
	}
	return card && servers > 1
}

// Prefer the actual channel, then its only line, then the same card the
// next viewer would use. Include viewers newer than the last heartbeat.
func (a *App) preferredRecorder(ctx context.Context, id string, inputOnly bool) string {
	if !a.autoLiveRelay() {
		return ""
	}
	nodes, err := a.cluster.Nodes(ctx)
	if err != nil || !placeRecordings(nodes) {
		return ""
	}
	channel, account := livetv.ViewerRoute("channel", id), a.livetv.SingleLineHint(ctx, id)
	viewers := map[string]bool{}
	if a.playback != nil {
		for _, ps := range a.playback.RemoteSessions(ctx) {
			if ps.LiveChannel != nil && ps.LiveChannel.ID == id {
				viewers[ps.Node] = true
			}
		}
	}
	self := a.cluster.Self().ID
	for _, ps := range a.livetv.ViewingSessions() {
		if ps.LiveChannel != nil && ps.LiveChannel.ID == id {
			viewers[self] = true
		}
	}
	best, rank := "", 4
	for _, n := range nodes {
		if !n.Live || n.Draining || !n.Caps.LiveTVWorker || n.Caps.LiveTVRecorder == "" || n.LastSeenAge(time.Now()) >= 10*time.Second {
			continue
		}
		var score int
		switch {
		case viewers[n.ID] || slices.Contains(n.Caps.LiveTVInputs, channel):
			score = 1
		case account != "" && slices.Contains(n.Caps.LiveTVInputs, account):
			score = 2
		case !inputOnly && liveCard(n) && !n.Caps.LiveTVEncoderBusy:
			score = 3
		default:
			continue
		}
		if score < rank || score == rank && livetv.ViewerRoute(id, n.ID) < livetv.ViewerRoute(id, best) {
			best, rank = n.ID, score
		}
	}
	return best
}

func (a *App) recordingTarget(ctx context.Context, channel string, inputOnly bool) string {
	if kept := a.members.Load(); kept == nil || !placeRecordings(kept.nodes) {
		return ""
	}
	if inputOnly && a.livetv.KeepsLiveInput(ctx, channel) {
		return ""
	}
	target := a.preferredRecorder(ctx, channel, inputOnly)
	if target == a.cluster.Self().ID {
		return ""
	}
	return target
}

func (a *App) wakeRecording(ctx context.Context, target string) bool {
	raw, _ := json.Marshal(liveTVNotice{Kind: "record", NodeID: target})
	return a.cluster.Publish(ctx, liveTVNoticeTopic, raw) == nil
}
