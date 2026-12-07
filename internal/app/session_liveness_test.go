package app

import (
	"testing"

	"github.com/braedonsaunders/ether/internal/core"
)

func TestOverviewActivityAndRestartGateShareLivenessRule(t *testing.T) {
	const title = 42
	caps := core.ClientCaps{Protocol: "plex"}
	p := &activityPlayback{entries: map[string]*core.PlaySession{
		"playing":     {ID: "playing", Liveness: core.SessionLivenessPlaying, UserID: 1, ClientID: "tv", Client: caps, Key: title},
		"paused":      {ID: "paused", Liveness: core.SessionLivenessPaused, ViewerState: "paused"},
		"starting":    {ID: "starting", Liveness: core.SessionLivenessStarting},
		"idle":        {ID: "idle", Liveness: core.SessionLivenessIdle},
		"stopped":     {ID: "stopped", Liveness: core.SessionLivenessStopped, ViewerState: "stopped"},
		"prepared":    {ID: "prepared", PreparedOnly: true, Liveness: core.SessionLivenessStarting, UserID: 1, ClientID: "other-tv", Client: caps, Key: title},
		"replacement": {ID: "replacement", PreparedOnly: true, Liveness: core.SessionLivenessStarting, UserID: 1, ClientID: "tv", Client: caps, Key: title},
		"disc":        {ID: "disc", PreparedOnly: true, Liveness: core.SessionLivenessStarting, UserID: 1, ClientID: "tv", Client: caps, Key: title, IndependentRead: true},
	}}
	a := &App{brokerPlayback: p}
	owner := ownerPlayback{Playback: p, app: a}

	// Overview and Activity share the owner status projection.
	visible := ownerSessionStatuses(owner.Sessions())
	if len(visible) != 5 {
		t.Fatalf("visible sessions = %d, want playing, paused, and three starts", len(visible))
	}
	seen := map[string]core.SessionLivenessState{}
	for _, s := range visible {
		seen[s.ID] = s.Liveness
	}
	if seen["playing"] != core.SessionLivenessPlaying || seen["paused"] != core.SessionLivenessPaused ||
		seen["prepared"] != core.SessionLivenessStarting || seen["disc"] != core.SessionLivenessStarting ||
		seen["replacement"] != "" {
		t.Fatalf("unexpected visible set: %+v", seen)
	}

	// Restart/update gate counts ONLY actively playing streams (excludes paused, starting, idle, stopped, prepared).
	if got := a.activeSessionCount(); got != 1 {
		t.Fatalf("activeSessionCount = %d, want 1", got)
	}
	st := a.restartStatus()
	if st.Active != 1 {
		t.Fatalf("restartStatus.Active = %d, want 1", st.Active)
	}
	activeList, ok := st.Sessions.([]*core.PlaySession)
	if !ok || len(activeList) != 1 || activeList[0].ID != "playing" {
		t.Fatalf("restartStatus.Sessions = %+v, want only playing", st.Sessions)
	}

	// When the only playing stream pauses, restart gate immediately drops to 0 while Activity still shows it Paused.
	p.entries["playing"].Liveness = core.SessionLivenessPaused
	p.entries["playing"].ViewerState = "paused"
	if got := a.activeSessionCount(); got != 0 {
		t.Fatalf("activeSessionCount with only paused streams = %d, want 0", got)
	}
	if got := len(ownerSessionStatuses(owner.Sessions())); got != 5 {
		t.Fatalf("paused streams should remain visible in Activity/Overview, got %d", got)
	}

	delete(p.entries, "playing")
	for _, s := range ownerSessionStatuses(owner.Sessions()) {
		if s.ID == "replacement" {
			return
		}
	}
	t.Fatal("replacement should be visible when it is the only remaining source for the TV")
}
