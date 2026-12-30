package app

import (
	"context"
	"errors"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/braedonsaunders/ether/internal/cluster"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/livetv"
	"github.com/braedonsaunders/ether/internal/mediacheck"
	"github.com/braedonsaunders/ether/internal/nodewire/outbound"
)

func (a *App) automaticSharing() bool {
	if !a.autoManagedPrivate() || !a.clustered() {
		return false
	}
	cfg := a.cfg.Get()
	return cfg.Server.NodeRoles.FullServer() && !a.autoPrivateLoopbackBlocked(*cfg) &&
		(cfg.Transcode.AcceptRemoteTranscodes || a.cfg.EnvironmentLock("transcode.acceptRemoteTranscodes") == "")
}

func (a *App) autoLiveRelay() bool {
	return a.automaticSharing() && a.cfg.Get().LiveTV.NodeID == "" && a.livetv != nil
}

func liveCard(n cluster.Node) bool {
	return n.Caps.LiveTVRelay && n.Caps.Transcode && n.Caps.HardwareEncoderWorking && n.Caps.VideoTranscoding != "off"
}

func liveRelayMember(n cluster.Node) bool {
	return n.Live && n.Caps.LiveTVRelay && n.Caps.LiveTVWorker && n.Caps.Roles.FullServer() &&
		n.RemoteCompatible(1) && n.InternalAddress != "" && n.Incarnation != ""
}

func liveRoute(n cluster.Node) string { return livetv.ViewerRoute(n.ID, n.Incarnation) }

func (a *App) liveSessionRemote(id string) bool {
	if a.liveTVRemote() {
		return true
	}
	tag := livetv.SessionRoute(id)
	return tag != "" && a.autoLiveRelay() && tag != liveRoute(a.cluster.Self())
}

// New work chooses a node. Every later request follows the session even
// when the worker fills, starts draining or loses hardware acceleration.
func (a *App) viewerTransport(ctx context.Context, id string, target *cluster.Node, existing bool) (*url.URL, *outbound.Transport, error) {
	tag := livetv.SessionRoute(id)
	if target == nil && (tag == "" || !a.autoLiveRelay()) {
		return a.liveTVTransport(ctx, existing)
	}
	guard := a.deployment.getGuard()
	if guard == nil {
		return nil, nil, core.ErrNotAvailable
	}
	if target != nil {
		return a.privateTransport(ctx, guard, *target, false)
	}
	piece := mediacheck.Marked(ctx)
	if piece {
		ctx = forRunningLiveTV(ctx)
	}
	selectWorker := func(nodes []cluster.Node) *cluster.Node {
		for _, n := range nodes {
			if liveRelayMember(n) && liveRoute(n) == tag {
				return &n
			}
		}
		return nil
	}
	worker := selectWorker(a.membersForLiveTV(ctx).nodes)
	if worker == nil {
		nodes, err := a.cluster.Nodes(ctx)
		if err != nil {
			return nil, nil, err
		}
		worker = selectWorker(nodes)
	}
	if worker == nil {
		return nil, nil, core.ErrNotAvailable
	}
	return a.privateTransport(ctx, guard, *worker, piece)
}

// Only viewer calls can be made against a full server. Administrative,
// refresh, recording and guide calls remain exclusive to dedicated nodes.
func viewerOperation(path string) bool {
	switch path {
	case "control/tune", "control/tune-direct", "control/allowed-session", "control/encoded", "control/window",
		"control/running", "control/stop", "control/session", "control/sessions", "control/touch",
		"media/grant", "media/playlist", "media/segment", "media/resource", "media/dash", "media/dash-part", "media/http", "media/broker":
		return true
	}
	return false
}

// Some playback choices have no public JSON representation. Preserve them
// on the private hop without exposing them on frontend endpoints.
type liveTuneOptions struct {
	Screen                                              core.ScreenSize
	Override                                            core.OwnerPlaybackCaps
	DVForced, Forced                                    bool
	Pressed                                             time.Time
	Recovery, Browser                                   bool
	MaxHeightSource, Attempt                            string
	DeviceHeight, QualityHeight, QualityBitrate, Upload int
	Captured                                            bool
}

func (in *liveTVWorkRequest) prepareTune(ctx context.Context, a *App) {
	c := &in.Caps
	if c.Remote {
		if limit, budget := a.remoteUploadCap(ctx, in.Session, *c, true, c.MaxBitrateKbps, 0); budget && limit > 0 && (c.MaxBitrateKbps == 0 || limit < c.MaxBitrateKbps) {
			c.MaxBitrateKbps, c.UploadBudgetCapKbps = limit, limit
		}
	}
	in.Choices = &liveTuneOptions{Screen: c.Screen, Override: c.OwnerPlayback, DVForced: c.DVProfilesForced, Forced: c.ForcedOverrideApplied, Pressed: core.Pressed(ctx, time.Now()), Recovery: c.LiveRecoveryEncode, Browser: c.NativeBrowserLiveHLS,
		MaxHeightSource: c.MaxHeightSource, Attempt: c.ClientAttemptID, DeviceHeight: c.DeviceMaxHeight, Captured: c.DeviceMaxHeightCaptured,
		QualityHeight: c.QualityRuleMaxHeight, QualityBitrate: c.QualityRuleMaxBitrateKbps, Upload: c.UploadBudgetCapKbps}
}

func (in *liveTVWorkRequest) restoreTune(ctx context.Context) context.Context {
	if o := in.Choices; o != nil {
		c := &in.Caps
		c.Screen, c.OwnerPlayback, c.DVProfilesForced, c.ForcedOverrideApplied = o.Screen, o.Override, o.DVForced, o.Forced
		c.LiveRecoveryEncode, c.NativeBrowserLiveHLS = o.Recovery, o.Browser
		c.MaxHeightSource, c.ClientAttemptID = o.MaxHeightSource, o.Attempt
		c.DeviceMaxHeight, c.DeviceMaxHeightCaptured = o.DeviceHeight, o.Captured
		c.QualityRuleMaxHeight, c.QualityRuleMaxBitrateKbps, c.UploadBudgetCapKbps = o.QualityHeight, o.QualityBitrate, o.Upload
		ctx = core.WithPressed(ctx, o.Pressed)
	}
	in.Caps.DeferLivePlaylist = in.DeferPlaylist
	return ctx
}

var errLiveDeclined = errors.New("live tune not admitted")

func (a *App) admitCardTune(ctx context.Context, in liveTVWorkRequest) bool {
	if a.nodeDraining() || !a.autoLiveRelay() || !a.cfg.Get().LiveTV.AppsOffered() {
		return false
	}
	if in.ShareOnly {
		return a.livetv.KeepsLiveInput(ctx, in.ID)
	}
	return a.localHardwareEncoderWorking() && !a.transcoder.VideoEncoderBusy("")
}

// Choose before opening a provider line. Probing and recovery can turn an
// apparent copy into a conversion, and a steady broadcast has its own encoder.
// Keep the whole tune on one worker so that its line and timeline stay together.
func (a *App) routeLiveTune(ctx context.Context, viewer *core.User, id string, direct *frontend.DirectLiveTarget, caps core.ClientCaps, session string) (context.Context, frontend.LiveTVSessionInfo, error, bool) {
	var empty frontend.LiveTVSessionInfo
	if !a.autoLiveRelay() || viewer == nil || a.deployment.getGuard() == nil || a.privateProtocol() == 0 || !a.liveTVWorkAllowed() {
		return ctx, empty, nil, false
	}
	kept := a.members.Load()
	if kept == nil || !slices.ContainsFunc(kept.nodes, liveCard) {
		return ctx, empty, nil, false
	}
	self := a.cluster.Self()
	nodes, err := a.cluster.Nodes(ctx)
	if err != nil {
		return ctx, empty, nil, false
	}
	var cards, sharing []cluster.Node
	for _, n := range nodes {
		if !liveRelayMember(n) || n.Draining || n.LastSeenAge(time.Now()) >= clusterLiveAfter {
			continue
		}
		if liveCard(n) && !n.Caps.LiveTVEncoderBusy {
			cards = append(cards, n)
		}
		if id != "" && (n.Caps.LiveTVSessions > 0 || n.Caps.LiveTVRecordings > 0) {
			sharing = append(sharing, n)
		}
	}
	if len(cards) == 0 && len(sharing) == 0 {
		return ctx, empty, nil, false
	}
	local := livetv.WithViewerRoute(ctx, liveRoute(self), false)
	if a.livetv.KeepsLiveInput(ctx, id) {
		return local, empty, nil, false
	}
	// A fixed order keeps channel changes on the same worker and lets
	// different public servers share one provider input.
	slices.SortFunc(cards, func(x, y cluster.Node) int { return strings.Compare(x.ID, y.ID) })
	in := liveTVWorkFor(ctx, viewer)
	in.ID, in.Direct, in.Caps, in.Session = id, direct, liveTVClientCaps(caps), session
	in.DeferPlaylist = caps.DeferLivePlaylist
	method := "tune"
	if direct != nil {
		method = "tune-direct"
	}
	// Check a running input before a free card. Even another card may
	// already be recording on this provider's last line.
	for i, n := range append(sharing, cards...) {
		in.ShareOnly = i < len(sharing)
		if n.ID == self.ID {
			if i >= len(sharing) && a.admitCardTune(ctx, in) {
				return local, empty, nil, false
			}
			continue
		}
		if in.Choices == nil {
			in.prepareTune(ctx, a)
		}
		in.target = &n
		info, err := callLiveTVWorker[frontend.LiveTVSessionInfo](ctx, a, method, in)
		if ctx.Err() != nil {
			return ctx, empty, ctx.Err(), true
		}
		if errors.Is(err, errLiveDeclined) || errors.Is(err, frontend.ErrTranscodeCapacity) {
			continue
		}
		return ctx, info, err, true
	}
	return local, empty, nil, false
}

// Numeric Plex subscriptions are looked up in the authenticated viewer's
// session list. Include routed viewers before the next heartbeat counts them.
func (a *App) routedLiveSessions(ctx context.Context, u *core.User, local []frontend.LiveTVSessionInfo) []frontend.LiveTVSessionInfo {
	if !a.autoLiveRelay() || a.deployment.getGuard() == nil || u == nil {
		return local
	}
	kept := a.members.Load()
	if kept == nil || !slices.ContainsFunc(kept.nodes, func(n cluster.Node) bool { return liveCard(n) || n.Caps.LiveTVRouted }) {
		return local
	}
	self := a.cluster.Self().ID
	in := liveTVWorkFor(ctx, u)
	for _, node := range kept.nodes {
		if node.ID == self || !liveRelayMember(node) {
			continue
		}
		in.target = &node
		sessions, _ := callLiveTVWorker[[]frontend.LiveTVSessionInfo](ctx, a, "sessions", in)
		for _, ss := range sessions {
			if livetv.SessionRoute(ss.ID) == liveRoute(node) {
				local = append(local, ss)
			}
		}
	}
	return local
}
