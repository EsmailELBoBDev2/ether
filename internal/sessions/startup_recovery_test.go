package sessions

import (
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/store"
)

func TestPlexFireTVStartupRecoveryUsesOnlyTheFailedSource(t *testing.T) {
	for _, persistence := range []string{"memory", "database"} {
		t.Run(persistence, func(t *testing.T) {
			ctx := t.Context()
			deps := BrokerDeps{Now: time.Now}
			if persistence == "database" {
				deps.DB = store.OpenTest(t)
			}
			b := &Broker{deps: deps}
			caps := core.ClientCaps{Product: "Plex for Amazon FireTV", MaxHeight: 2160}
			viewer := &core.Viewer{ID: 7}
			device := core.Device{ID: "fire-cube"}
			episode := core.EpisodeKey(19, 1, 1)
			info := core.MediaInfo{Container: "mkv", BitrateKbps: 14701, Streams: []core.StreamInfo{
				{Type: "video", Codec: "h264", Width: 1920, Height: 1080},
			}}
			failedSource := &core.PlaySession{ID: "old-play", Key: episode, Info: info,
				Source: &revisionSource{id: "first-release", name: "episode.mkv", size: 1024}}
			binding := &brokerSession{public: frontend.Session{Protocol: "plex", ViewerID: viewer.ID, Device: device, Item: episode}, caps: caps}
			// Simulate an observation created by the previous device-wide policy.
			b.rememberStartupVideoFailure(ctx, binding, "", startupAVCEncode, 1080)
			tryRecovery := func(ps *core.PlaySession) (frontend.PlanRequest, bool) {
				req := frontend.PlanRequest{Protocol: "plex", Viewer: viewer, Device: device, Item: ps.Key, Caps: caps,
					Intent: frontend.PlayIntent{Options: core.DecideOptions{DirectStream: true, Protocol: core.ProtocolHLS}}}
				recovered := b.applyStartupRecovery(ctx, &req, ps, ps.Info, core.Decision{Kind: core.DecisionDirectPlay})
				return req, recovered
			}
			if req, recovered := tryRecovery(failedSource); recovered || !req.Intent.Options.DirectStream {
				t.Fatalf("legacy observation changed Original playback: %+v", req)
			}

			prefix := startupFailurePrefix("plex", caps, failedSource)
			b.rememberStartupVideoFailure(ctx, binding, prefix, startupAVCEncode, 1080)
			retry := *failedSource
			retry.ID = "new-play"
			if req, recovered := tryRecovery(&retry); !recovered || !req.Caps.StartupAVC ||
				req.Caps.MaxHeight != 720 || req.Caps.MaxBitrateKbps != 4000 {
				t.Fatalf("same source lost its compatibility retry: %+v", req)
			}
			nextEpisode := retry
			nextEpisode.Key = core.EpisodeKey(19, 1, 2)
			replacement := retry
			replacement.Source = &revisionSource{id: "other-release", name: "episode.mkv", size: 2048}
			for _, ps := range []*core.PlaySession{&nextEpisode, &replacement} {
				if req, recovered := tryRecovery(ps); recovered || !req.Intent.Options.DirectStream ||
					req.Caps.MaxHeight != 2160 || req.Caps.MaxBitrateKbps != 0 {
					t.Fatalf("a different source inherited the compatibility retry: %+v", req)
				}
			}
			key := deviceKey{viewer: viewer.ID, protocol: "plex", device: device.ID}
			if got := b.startupVideoFailuresForVersion(ctx, key, "", ""); len(got) != 1 || got[startupAVCEncode] != 1080 {
				t.Fatalf("device-wide policy read scoped evidence: %v", got)
			}
		})
	}
}

func TestPlexFireTVLoaderTransitionDoesNotRecordStartupFailure(t *testing.T) {
	ctx := t.Context()
	caps := core.ClientCaps{Product: "Plex for Android (TV)", Model: "AFTR"}
	ps := &core.PlaySession{ID: "play", Key: core.EpisodeKey(19, 1, 1), BytesServed: 1024,
		Experience: &core.PlayExperience{Requested: true},
		Info:       core.MediaInfo{Streams: []core.StreamInfo{{Type: "video", Codec: "h264", Width: 1920, Height: 1080}}}}
	device := core.Device{ID: "fire-cube"}
	binding := &brokerSession{
		public: frontend.Session{ID: "plex-session", Protocol: "plex", Item: ps.Key, ViewerID: 7, Device: device, StartedAt: time.Now()},
		playID: ps.ID, caps: caps, opts: core.DecideOptions{DirectPlay: true, DirectStream: true},
		decision: core.Decision{Kind: core.DecisionRemux, VideoCopy: true},
	}
	b := &Broker{deps: BrokerDeps{Now: time.Now, Playback: &fakePlayback{sessions: map[string]*core.PlaySession{ps.ID: ps}}},
		sessions: map[string]*brokerSession{binding.public.ID: binding}}
	start := frontend.PlanRequest{Protocol: "plex", Viewer: &core.Viewer{ID: 7}, Item: ps.Key, Device: device, Caps: caps,
		Intent: frontend.PlayIntent{Options: core.DecideOptions{DirectStream: true}}}
	key := deviceKey{viewer: 7, protocol: "plex", device: device.ID}
	prefix := startupFailurePrefix("plex", caps, ps)
	b.noteClientStartupRetry(ctx, start, ps, binding.public.ID)
	if got := b.startupVideoFailuresForVersion(ctx, key, prefix, ""); len(got) != 0 {
		t.Fatalf("ordinary loader transition counted as a failure: %v", got)
	}

	binding.decision.Kind = core.DecisionDirectPlay
	b.noteClientStartupRetry(ctx, start, ps, binding.public.ID)
	if got := b.startupVideoFailuresForVersion(ctx, key, prefix, ""); got["h264"] != 1080 {
		t.Fatalf("retry after serving a direct file lost its failure evidence: %v", got)
	}
}

func TestStartupFailureLifetimeAndDeclaration(t *testing.T) {
	for _, persistent := range []bool{false, true} {
		name := "memory"
		if persistent {
			name = "database"
		}
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			now := time.Now()
			deps := BrokerDeps{Now: func() time.Time { return now }}
			if persistent {
				deps.DB = store.OpenTest(t)
			}
			b := &Broker{deps: deps}
			item := core.MovieKey(7)
			key := deviceKey{viewer: 7, protocol: "jellyfin", device: "device"}
			viewer := &core.Viewer{ID: key.viewer}
			device := core.Device{ID: key.device}
			caps := core.ClientCaps{Version: "8.5.12", VideoCodecs: []string{"h264", "hevc"}}
			binding := &brokerSession{public: frontend.Session{Protocol: key.protocol, ViewerID: key.viewer, Device: device}, caps: caps}
			b.storePlayCaps(ctx, key.viewer, key.protocol, key.device, caps)
			b.rememberStartupVideoFailure(ctx, binding, "", startupAVCEncode, 1080)
			ps := &core.PlaySession{Info: core.MediaInfo{Streams: []core.StreamInfo{{Type: "video", Codec: "h264", Width: 1920, Height: 1080}}}}
			req := frontend.PlanRequest{Viewer: viewer, Protocol: key.protocol, Device: device, Item: item, Caps: caps}
			req.Intent.Options.UserSelectedQuality = true
			if b.applyStartupRecovery(ctx, &req, ps, ps.Info, core.Decision{Kind: core.DecisionDirectPlay}) {
				t.Fatal("remembered failure overrode explicit playback quality")
			}
			req.Intent.Options.UserSelectedQuality = false
			req.Intent.Options.QualityPinned = true // a routine MediaBrowser bitrate limit
			if !b.applyStartupRecovery(ctx, &req, ps, ps.Info, core.Decision{Kind: core.DecisionDirectPlay}) {
				t.Fatal("routine bitrate limit disabled automatic startup recovery")
			}
			if got := b.startupVideoFailuresForVersion(ctx, key, "", caps.Version); got[startupAVCEncode] != 1080 {
				t.Fatalf("missing current failure: %v", got)
			}
			now = now.Add(24*time.Hour + time.Second)
			if got := b.startupVideoFailuresForVersion(ctx, key, "", caps.Version); len(got) != 0 {
				t.Fatalf("expired failure survived: %v", got)
			}
			b.rememberStartupVideoFailure(ctx, binding, "", startupAVCEncode, 1080)
			b.refreshStartupClientVersion(ctx, key.viewer, key.protocol, key.device, "8.5.13")
			if got := b.startupVideoFailuresForVersion(ctx, key, "", "8.5.13"); len(got) != 0 {
				t.Fatalf("updated app inherited a failure: %v", got)
			}
			caps.Version = "8.5.13"
			binding.caps = caps
			b.rememberStartupVideoFailure(ctx, binding, "", startupAVCEncode, 1080)
			caps.VideoCodecs = []string{"h264"}
			b.storePlayCaps(ctx, key.viewer, key.protocol, key.device, caps)
			if got := b.startupVideoFailuresForVersion(ctx, key, "", caps.Version); len(got) != 0 {
				t.Fatalf("changed decoder declaration inherited a failure: %v", got)
			}
		})
	}
}
