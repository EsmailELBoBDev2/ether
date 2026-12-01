package sessions

import (
	"context"
	"io"
	"slices"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/disc"
	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/iso"
)

type fakeDiscMediaSource struct {
	menus iso.Menus
	media core.DiscMedia
}

func (f fakeDiscMediaSource) ReadAt([]byte, int64) (int, error) { return 0, io.EOF }
func (f fakeDiscMediaSource) Size() int64                       { return 1024 }
func (f fakeDiscMediaSource) Name() string                      { return "disc.iso" }
func (f fakeDiscMediaSource) ReleaseID() string                 { return "disc-release" }
func (f fakeDiscMediaSource) Close() error                      { return nil }
func (f fakeDiscMediaSource) DiscMenus() iso.Menus              { return f.menus }
func (f fakeDiscMediaSource) OpenDisc(context.Context, context.Context) (core.DiscMedia, error) {
	return f.media, nil
}

type fakeDiscMedia struct{}

func (fakeDiscMedia) Open(context.Context, string) (disc.File, error) { return nil, io.EOF }
func (fakeDiscMedia) OpenImage(context.Context) (disc.File, error)    { return nil, io.EOF }
func (fakeDiscMedia) Close() error                                    { return nil }
func (fakeDiscMedia) Select(_ context.Context, _ disc.PlaybackTarget) (core.MediaSource, error) {
	return fakeDiscMediaSource{}, nil
}

type fakeDiscPlayback struct {
	fakePlayback
	openSession *core.PlaySession
	info        core.MediaInfo
}

func (f *fakeDiscPlayback) PrepareSurface(_ context.Context, _ *core.User, _ core.RatingKey, _ core.ClientCaps, _ string, _ bool) (*core.PlaySession, error) {
	return f.openSession, nil
}

func (f *fakeDiscPlayback) PrepareKind(_ context.Context, _ *core.User, in core.KindInput, _ core.ClientCaps) (*core.PlaySession, error) {
	ps := &core.PlaySession{
		ID:         in.SourceID,
		Info:       f.info,
		Resolution: &core.Resolution{Release: core.Release{ID: in.SourceID, Protocol: core.ProtocolHTTP}},
	}
	f.mu.Lock()
	if f.sessions == nil {
		f.sessions = map[string]*core.PlaySession{}
	}
	f.sessions[ps.ID] = ps
	f.mu.Unlock()
	return ps, nil
}

func (f *fakeDiscPlayback) SessionForKind(int64, string, core.RatingKey) (*core.PlaySession, bool) {
	return nil, false
}

func testDiscClientCaps() core.ClientCaps {
	return core.ClientCaps{
		Product:       "Vela",
		Platform:      "android-tv",
		Containers:    []string{"mp4", "mkv"},
		HLSContainers: []string{"fmp4"},
		VideoCodecs:   []string{"h264", "hevc"},
		AudioCodecs:   []string{"aac", "ac3"},
		HDR10:         true,
		HDRFormats:    []string{"hdr10"},
		Profiles: &core.ClientCapabilityProfiles{
			DirectPlay: []core.ClientDirectPlayProfile{
				{MediaType: "Video", Containers: []string{"mp4", "mkv"}, VideoCodecs: []string{"h264", "hevc"}, AudioCodecs: []string{"aac", "ac3"}},
			},
			Transcoding: []core.ClientTranscodeProfile{
				{MediaType: "Video", Delivery: "hls", Containers: []string{"mp4"}, VideoCodecs: []string{"h264", "hevc"}, AudioCodecs: []string{"aac", "ac3"}},
			},
		},
	}
}

func newTestDiscBroker(t *testing.T, info core.MediaInfo, videoOff bool) (*Broker, *fakeDiscPlayback) {
	t.Helper()
	item := core.MovieKey(1)
	discSrc := fakeDiscMediaSource{
		menus: iso.Menus{Format: "bluray", TopMenu: disc.HDMV},
		media: fakeDiscMedia{},
	}
	openSession := &core.PlaySession{
		ID:         "disc-open",
		Key:        item,
		Source:     discSrc,
		Info:       info,
		Resolution: &core.Resolution{Release: core.Release{ID: "disc-release", Protocol: core.ProtocolHTTP}},
	}
	pb := &fakeDiscPlayback{
		fakePlayback: fakePlayback{
			sessions: map[string]*core.PlaySession{
				"disc-open": openSession,
			},
			limit: 8,
		},
		openSession: openSession,
		info:        info,
	}
	active := func(_ context.Context, id int64) (*core.Viewer, error) {
		return &core.Viewer{ID: id}, nil
	}
	b, err := NewBroker(BrokerDeps{
		SurfacePolicy: testSessionPolicy,
		Events:        NewEventBus(nil, active),
		Playback:      pb,
		Transcoder:    profileTranscoder{},
		Progress:      &fakeProgress{},
		Now:           time.Now,
		ActiveViewer:  active,
		CanPlay:       func(*core.Viewer, bool, time.Time) bool { return true },
		BitrateLimit:  func(*core.Viewer) int { return 0 },
		OnTimeline:    func(*core.Viewer, core.RatingKey, time.Duration, time.Duration, string) {},
		Lookup: func(_ context.Context, _ *core.Viewer, _ core.Device, k core.RatingKey) (*core.Title, error) {
			return &core.Title{Key: k, Type: core.TypeMovie}, nil
		},
		VideoTranscodingOff: func() bool { return videoOff },
	})
	if err != nil {
		t.Fatalf("NewBroker: %v", err)
	}
	t.Cleanup(func() { b.Close(context.Background()) })
	return b, pb
}

func TestOpenDiscMenuBackgroundUsesSafeH264SDRFormatAndPreservesFeatureCaps(t *testing.T) {
	uhdInfo := core.MediaInfo{
		Container:   "mpegts",
		Duration:    2 * time.Hour,
		BitrateKbps: 74910,
		Streams: []core.StreamInfo{
			{
				Index: 0, Type: "video", Codec: "hevc", Width: 3840, Height: 2160,
				BitDepth: 10, ColorTransfer: "smpte2084", ColorPrimaries: "bt2020",
				BitrateKbps: 70000,
			},
			{Index: 1, Type: "audio", Codec: "truehd", Channels: 8, BitrateKbps: 4500},
		},
	}
	b, _ := newTestDiscBroker(t, uhdInfo, false)
	viewer := &core.Viewer{ID: 1}
	dev := core.Device{ID: "tx1-box", Platform: "android-tv"}
	item := core.MovieKey(1)
	caps := testDiscClientCaps()
	baseIntent := frontend.PlayIntent{
		DeclaredCaps: true,
		Options: frontend.DecideOptions{
			ToneMapMaxHeight: 720,
			DirectPlay:       true,
			DirectStream:     true,
			AudioStream:      -1,
			SubtitleStream:   -1,
		},
	}

	opened, err := b.OpenDisc(t.Context(), t.Context(), frontend.PlanRequest{
		Protocol: "vela", Viewer: viewer, Device: dev, Item: item, Caps: caps, Intent: baseIntent,
	}, "topMenu")
	if err != nil {
		t.Fatalf("OpenDisc: %v", err)
	}
	t.Cleanup(opened.Close)

	pl := 100
	menuIntent := baseIntent
	menuIntent.Position = 126 * time.Second
	menuIntent.ViewerPlay = false
	menuIntent.Queued = true
	menuIntent.DeclaredCaps = false

	// 1. 720p viewport menu background -> 720p H.264 SDR transcode (never raw 75 Mbps 4K HEVC HDR10 copy).
	menuPlan, err := opened.Plan(t.Context(), disc.PlaybackTarget{Playlist: &pl, StartSeconds: 126, Menu: true}, menuIntent)
	if err != nil {
		t.Fatalf("menu plan (720p viewport): %v", err)
	}
	d := menuPlan.Decision
	if d.Kind != core.DecisionTranscode || d.VideoCopy || d.VideoCodec != "h264" || !d.ToneMap || d.MaxHeight != 720 || d.BitrateKbps > discMenuMaxBitrateKbps {
		t.Fatalf("720p menu decision = %+v, want transcode h264 SDR 720p <=%d kbps", d, discMenuMaxBitrateKbps)
	}
	if menuPlan.OriginalOverClientCap != nil {
		t.Fatalf("menu plan should not attach OriginalOverClientCap: %+v", menuPlan.OriginalOverClientCap)
	}

	// 2. 4K viewport menu background -> capped at 1080p H.264 SDR.
	menu4KIntent := menuIntent
	menu4KIntent.Options.ToneMapMaxHeight = 2160
	menu4KPlan, err := opened.Plan(t.Context(), disc.PlaybackTarget{Playlist: &pl, StartSeconds: 126, Menu: true}, menu4KIntent)
	if err != nil {
		t.Fatalf("menu plan (4K viewport): %v", err)
	}
	d = menu4KPlan.Decision
	if d.Kind != core.DecisionTranscode || d.VideoCopy || d.VideoCodec != "h264" || !d.ToneMap || d.MaxHeight != 1080 {
		t.Fatalf("4K-viewport menu decision = %+v, want transcode h264 SDR 1080p", d)
	}

	// 3. Authored feature playback on the same disc keeps full negotiated 4K HEVC HDR10 caps.
	featureIntent := baseIntent
	featureIntent.ViewerPlay = true
	featurePlan, err := opened.Plan(t.Context(), disc.PlaybackTarget{Playlist: &pl, StartSeconds: 0, Menu: false}, featureIntent)
	if err != nil {
		t.Fatalf("feature plan: %v", err)
	}
	fd := featurePlan.Decision
	if fd.Kind != core.DecisionRemux || !fd.VideoCopy || fd.VideoCodec != "hevc" || fd.ToneMap || fd.MaxHeight != 2160 {
		t.Fatalf("feature decision = %+v, want 4K HEVC HDR10 remux", fd)
	}

	// 4. Original caller caps/profiles were never mutated by menu constraints.
	if !caps.HDR10 || !slices.Contains(caps.VideoCodecs, "hevc") || !slices.Contains(caps.Profiles.Transcoding[0].VideoCodecs, "hevc") {
		t.Fatalf("caller caps mutated by menu plan: %+v", caps)
	}
}

func TestOpenDiscMenuRemuxesNative1080pH264SDRAndRespectsVideoOff(t *testing.T) {
	t.Run("native 1080p h264 sdr menu remuxes without re-encoding", func(t *testing.T) {
		hdInfo := core.MediaInfo{
			Container:   "mpegts",
			Duration:    time.Minute,
			BitrateKbps: 12000,
			Streams: []core.StreamInfo{
				{Index: 0, Type: "video", Codec: "h264", Width: 1920, Height: 1080, Profile: "high", Level: 41, BitrateKbps: 11500},
				{Index: 1, Type: "audio", Codec: "ac3", Channels: 2, BitrateKbps: 384},
			},
		}
		b, _ := newTestDiscBroker(t, hdInfo, false)
		opened, err := b.OpenDisc(t.Context(), t.Context(), frontend.PlanRequest{
			Protocol: "vela", Viewer: &core.Viewer{ID: 1}, Device: core.Device{ID: "tv-1080", Platform: "android-tv"},
			Item: core.MovieKey(1), Caps: testDiscClientCaps(),
			Intent: frontend.PlayIntent{Options: frontend.DecideOptions{ToneMapMaxHeight: 1080, DirectPlay: true, DirectStream: true, AudioStream: -1, SubtitleStream: -1}},
		}, "topMenu")
		if err != nil {
			t.Fatalf("OpenDisc: %v", err)
		}
		t.Cleanup(opened.Close)

		pl := 10
		plan, err := opened.Plan(t.Context(), disc.PlaybackTarget{Playlist: &pl, Menu: true}, frontend.PlayIntent{
			Queued:  true,
			Options: frontend.DecideOptions{ToneMapMaxHeight: 1080, DirectPlay: true, DirectStream: true, AudioStream: -1, SubtitleStream: -1},
		})
		if err != nil {
			t.Fatalf("menu plan: %v", err)
		}
		if plan.Decision.Kind != core.DecisionRemux || !plan.Decision.VideoCopy || plan.Decision.VideoCodec != "h264" || plan.Decision.ToneMap || plan.Decision.MaxHeight != 1080 {
			t.Fatalf("1080p H.264 SDR menu decision = %+v, want remux copy", plan.Decision)
		}
	})

	t.Run("high-bitrate 1080p h264 sdr menu transcodes below menu cap", func(t *testing.T) {
		heavyHDInfo := core.MediaInfo{
			Container:   "mpegts",
			Duration:    time.Minute,
			BitrateKbps: 35000,
			Streams: []core.StreamInfo{
				{Index: 0, Type: "video", Codec: "h264", Width: 1920, Height: 1080, Profile: "high", Level: 41, BitrateKbps: 34000},
				{Index: 1, Type: "audio", Codec: "ac3", Channels: 2, BitrateKbps: 384},
			},
		}
		b, _ := newTestDiscBroker(t, heavyHDInfo, false)
		opened, err := b.OpenDisc(t.Context(), t.Context(), frontend.PlanRequest{
			Protocol: "vela", Viewer: &core.Viewer{ID: 1}, Device: core.Device{ID: "tv-1080", Platform: "android-tv"},
			Item: core.MovieKey(1), Caps: testDiscClientCaps(),
			Intent: frontend.PlayIntent{Options: frontend.DecideOptions{ToneMapMaxHeight: 1080, DirectPlay: true, DirectStream: true, AudioStream: -1, SubtitleStream: -1}},
		}, "topMenu")
		if err != nil {
			t.Fatalf("OpenDisc: %v", err)
		}
		t.Cleanup(opened.Close)

		pl := 10
		plan, err := opened.Plan(t.Context(), disc.PlaybackTarget{Playlist: &pl, Menu: true}, frontend.PlayIntent{
			Queued:  true,
			Options: frontend.DecideOptions{ToneMapMaxHeight: 1080, DirectPlay: true, DirectStream: true, AudioStream: -1, SubtitleStream: -1},
		})
		if err != nil {
			t.Fatalf("menu plan: %v", err)
		}
		if plan.Decision.Kind != core.DecisionTranscode || plan.Decision.VideoCopy || plan.Decision.BitrateKbps > discMenuMaxBitrateKbps {
			t.Fatalf("high-bitrate menu decision = %+v, want transcode <=%d kbps", plan.Decision, discMenuMaxBitrateKbps)
		}
	})

	t.Run("video transcoding off keeps client remux instead of failing menu", func(t *testing.T) {
		uhdInfo := core.MediaInfo{
			Container:   "mpegts",
			Duration:    time.Minute,
			BitrateKbps: 74910,
			Streams: []core.StreamInfo{
				{Index: 0, Type: "video", Codec: "hevc", Width: 3840, Height: 2160, BitDepth: 10, ColorTransfer: "smpte2084", ColorPrimaries: "bt2020", BitrateKbps: 70000},
				{Index: 1, Type: "audio", Codec: "ac3", Channels: 2, BitrateKbps: 384},
			},
		}
		b, _ := newTestDiscBroker(t, uhdInfo, true)
		opened, err := b.OpenDisc(t.Context(), t.Context(), frontend.PlanRequest{
			Protocol: "vela", Viewer: &core.Viewer{ID: 1}, Device: core.Device{ID: "tv-4k", Platform: "android-tv"},
			Item: core.MovieKey(1), Caps: testDiscClientCaps(),
			Intent: frontend.PlayIntent{Options: frontend.DecideOptions{ToneMapMaxHeight: 1080, DirectPlay: true, DirectStream: true, AudioStream: -1, SubtitleStream: -1}},
		}, "topMenu")
		if err != nil {
			t.Fatalf("OpenDisc: %v", err)
		}
		t.Cleanup(opened.Close)

		pl := 100
		plan, err := opened.Plan(t.Context(), disc.PlaybackTarget{Playlist: &pl, Menu: true}, frontend.PlayIntent{
			Queued:  true,
			Options: frontend.DecideOptions{ToneMapMaxHeight: 1080, DirectPlay: true, DirectStream: true, AudioStream: -1, SubtitleStream: -1},
		})
		if err != nil {
			t.Fatalf("menu plan with video transcoding off failed: %v", err)
		}
		if plan.Decision.Kind != core.DecisionRemux || !plan.Decision.VideoCopy || plan.Decision.VideoCodec != "hevc" {
			t.Fatalf("video-off menu decision = %+v, want HEVC remux copy", plan.Decision)
		}
	})
}
