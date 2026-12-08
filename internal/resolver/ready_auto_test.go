package resolver

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/debrid"
	"github.com/braedonsaunders/ether/internal/vault"
)

type gatedReadyIndexer struct {
	fakeIndexer
	finish <-chan struct{}
}

func (i *gatedReadyIndexer) SearchWith(ctx context.Context, _ core.SearchRequest, _ func([]core.Release)) ([]core.Release, error) {
	select {
	case <-i.finish:
		return i.releases, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

type readyCountingHealth struct {
	calls atomic.Int32
	ok    bool
	err   error
}

func (h *readyCountingHealth) Check(context.Context, []byte) (bool, error) {
	h.calls.Add(1)
	return h.ok, h.err
}

func TestPreparedAutoRanksReadySourcesBeforeLiveSearchFinishes(t *testing.T) {
	for _, tc := range []struct {
		name           string
		mobile         bool
		videoOff       bool
		preferredAudio bool
	}{
		{name: "encoder available keeps higher-scoring UHD"},
		{name: "iPhone starts the prepared release with a cold cache", mobile: true},
		{name: "disabled encoder uses SDR copy", videoOff: true},
		{name: "wrong audio waits for preferred language", preferredAudio: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				finish := make(chan struct{})
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				clock := &fakeClock{t: time.Date(2026, 12, 4, 2, 52, 57, 0, time.UTC)}
				title := &core.Title{Key: core.MovieKey(438631), IDs: core.IDs{TMDB: 438631}, Type: core.TypeMovie, Title: "Dune", Year: 2021, Language: "en", Released: time.Date(2021, 9, 15, 0, 0, 0, 0, time.UTC)}
				cfg := testCfg()
				cfg.Resolver.PreferDirectVersions = "only"
				cfg.Resolver.OptimisticStart = true
				dv := withParsed(rel("stored", "Dune 2021 2160p BluRay REMUX DV HDR ENG LATINO CASTELLANO HINDI ITA FRE GER DDP5 1 H265 MP4 BEN THE MEN", 70000))
				hd := vault.Entry{Key: "bt:ade449279c83427964987c34c28ee1256adf2e3c", Kind: vault.KindTorrent,
					Name: "Dune 2021 BluRay 1080p DDP 5 1 x264-hallowed", Size: 12000 << 20, Health: vault.HealthOK}
				hdID := vault.ReleaseFor(hd).ID
				later := withParsed(rel("later", "Dune.2021.1080p.BluRay.x264.DUAL-C76", 14000))
				ix := &gatedReadyIndexer{
					finish:      finish,
					fakeIndexer: fakeIndexer{releases: []core.Release{later}},
				}
				s := New(ix, fakeHealth{}, nil, cfg, Options{
					Now:   clock.now,
					Vault: &replayVault{entries: []vault.Entry{hd}},
					ReleaseTitleIDs: func(_ context.Context, kind core.MediaType, name string) (core.IDs, error) {
						if kind == core.TypeMovie && name == "Dune 2021" {
							return title.IDs, nil
						}
						return core.IDs{}, nil
					},
					ProbedMedia: func(r core.Release) (core.MediaInfo, bool) {
						video := core.StreamInfo{Type: "video", Codec: "h264", Width: 1920, Height: 1080}
						switch r.ID {
						case dv.ID:
							video.Codec, video.Width, video.Height = "hevc", 3840, 2160
						case hdID:
						default:
							return core.MediaInfo{}, false
						}
						return core.MediaInfo{Container: "mkv", Streams: []core.StreamInfo{
							video, {Type: "audio", Codec: "eac3", Language: "en"},
						}}, true
					},
				})
				defer s.Close()
				caps := appleTVCaps()
				caps.Protocol = "vela"
				if tc.mobile {
					caps.Platform, caps.Device = "iOS", "iPhone"
				}
				caps.NoVideoTranscode = tc.videoOff
				ctx = core.WithIndexerPurpose(ctx, core.IndexerPurposePlayback)
				ctx, search := core.WithAudioSearch(ctx, func(core.Release) bool { return false })
				if tc.preferredAudio {
					search.SetPreference(func(r core.Release, _ core.MediaInfo) core.AudioEvidence {
						if r.ID == later.ID {
							return core.AudioMultilingual
						}
						return core.AudioUnknown
					})
				}
				decide := func(info core.MediaInfo, _ *core.Resolution) core.Decision {
					if info.Video().Codec == "hevc" {
						return core.Decision{Kind: core.DecisionTranscode, ToneMap: true}
					}
					return core.Decision{Kind: core.DecisionRemux, VideoCopy: true}
				}
				ctx = core.WithSourceDecision(ctx, core.SourceDecision{
					Options: core.DecideOptions{DirectStream: true, AudioStream: -1, SubtitleStream: -1},
					Decide:  decide,
					Compatibility: func(info core.MediaInfo, res *core.Resolution, _ core.ClientCaps) core.Decision {
						return decide(info, res)
					},
				})
				var got *core.Resolution
				var err error
				go func() {
					got, err = s.RecheckPreparedAuto(ctx, core.ResolveRequest{Title: title, Client: caps},
						&core.Resolution{Release: dv, NZB: []byte("stored-payload"), HealthVerified: true})
				}()
				synctest.Wait()
				if tc.preferredAudio {
					if got != nil || err != nil {
						t.Fatalf("selected wrong audio before live results: %+v, %v", got, err)
					}
					close(finish)
					synctest.Wait()
					if err != nil || got == nil || got.Release.ID != later.ID {
						t.Fatalf("after live search got %+v, %v, want %q", got, err, later.ID)
					}
					return
				}
				wantID, wantPayload := dv.ID, "stored-payload"
				if tc.videoOff {
					wantID, wantPayload = hdID, "nzb:"+hdID
				}
				if err != nil || got == nil || got.Release.ID != wantID || string(got.NZB) != wantPayload {
					t.Fatalf("before releasing live search got %+v, %v, want ready release %q", got, err, wantID)
				}
				if _, ok := s.peekSearchCacheFor(searchRequestFor(title)); ok {
					t.Fatal("live results appeared in cache before the indexer answered")
				}
				close(finish)
				synctest.Wait()
				if results, ok := s.peekSearchCacheFor(searchRequestFor(title)); !ok || len(results) != 1 || results[0].ID != "later" {
					t.Fatalf("background discovery did not populate the cache: %+v, hit=%t", results, ok)
				}
			})
		})
	}
}

func TestPreparedAutoMobileQualificationGuards(t *testing.T) {
	title := &core.Title{Key: core.MovieKey(438631), IDs: core.IDs{TMDB: 438631}, Type: core.TypeMovie, Title: "Dune", Year: 2021, Language: "en", Released: time.Date(2021, 9, 15, 0, 0, 0, 0, time.UTC)}
	dv := withParsed(rel("stored", "Dune.2021.2160p.UHD.BluRay.x265-STORED", 40000))
	hdVault := vault.Entry{
		Key:    "bt:ade449279c83427964987c34c28ee1256adf2e3c",
		Kind:   vault.KindTorrent,
		Name:   "Dune.2021.1080p.BluRay.x264-VAULT",
		Size:   12000 << 20,
		Health: vault.HealthOK,
	}
	hdVaultRel := vault.ReleaseFor(hdVault)
	liveRel := withParsed(rel("live", "Dune.2021.1080p.BluRay.x264-LIVE", 10000))

	mobileCaps := func() core.ClientCaps {
		caps := appleTVCaps()
		caps.Protocol = "vela"
		caps.Platform, caps.Device = "iOS", "iPhone"
		return caps
	}
	probed := func(r core.Release) (core.MediaInfo, bool) {
		video := core.StreamInfo{Type: "video", Codec: "h264", Width: 1920, Height: 1080}
		if r.ID == dv.ID {
			video = core.StreamInfo{Type: "video", Codec: "hevc", Width: 3840, Height: 2160}
		}
		return core.MediaInfo{Container: "mkv", Streams: []core.StreamInfo{
			video, {Type: "audio", Codec: "aac", Language: "en"},
		}}, true
	}

	t.Run("policy ceiling rejects prepared and does not start uncached vault on mobile cold cache", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			finish := make(chan struct{})
			cfg := testCfg()
			cfg.Quality.Default = "hd-cap"
			cfg.Quality.Profiles = []core.QualityProfile{{Name: "hd-cap", MaxHeight: 1080}}
			ix := &gatedReadyIndexer{finish: finish, fakeIndexer: fakeIndexer{releases: []core.Release{liveRel}}}
			s := New(ix, fakeHealth{}, nil, cfg, Options{
				Vault:       &replayVault{entries: []vault.Entry{hdVault}},
				ProbedMedia: probed,
			})
			defer s.Close()

			ctx := core.WithIndexerPurpose(t.Context(), core.IndexerPurposePlayback)
			var got *core.Resolution
			var err error
			go func() {
				got, err = s.RecheckPreparedAuto(ctx, core.ResolveRequest{Title: title, Client: mobileCaps()},
					&core.Resolution{Release: dv, NZB: []byte("stored-payload"), HealthVerified: true})
			}()
			synctest.Wait()
			if got != nil || err != nil {
				t.Fatalf("mobile cold cache started disqualified prepared or uncached vault release: %+v, %v", got, err)
			}
			close(finish)
			synctest.Wait()
			if err != nil || got == nil || (got.Release.ID != liveRel.ID && got.Release.ID != hdVaultRel.ID) {
				t.Fatalf("after live discovery got %+v, %v", got, err)
			}
		})
	})

	t.Run("recently failed prepared release is not reused", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			finish := make(chan struct{})
			ix := &gatedReadyIndexer{finish: finish, fakeIndexer: fakeIndexer{releases: []core.Release{liveRel}}}
			s := New(ix, fakeHealth{}, nil, testCfg(), Options{ProbedMedia: probed})
			defer s.Close()

			s.noteFailedHealth(dv.ID)
			ctx := core.WithIndexerPurpose(t.Context(), core.IndexerPurposePlayback)
			var got *core.Resolution
			var err error
			go func() {
				got, err = s.RecheckPreparedAuto(ctx, core.ResolveRequest{Title: title, Client: mobileCaps()},
					&core.Resolution{Release: dv, NZB: []byte("stored-payload"), HealthVerified: true})
			}()
			synctest.Wait()
			if got != nil || err != nil {
				t.Fatalf("reused recently failed prepared release before live search: %+v, %v", got, err)
			}
			close(finish)
			synctest.Wait()
			if err != nil || got == nil || got.Release.ID != liveRel.ID {
				t.Fatalf("after live search got %+v, %v; want %q", got, err, liveRel.ID)
			}
		})
	})

	t.Run("dead vault prepared release is rejected", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			finish := make(chan struct{})
			deadVault := hdVault
			deadVault.Health = vault.HealthDead
			ix := &gatedReadyIndexer{finish: finish, fakeIndexer: fakeIndexer{releases: []core.Release{liveRel}}}
			s := New(ix, fakeHealth{}, nil, testCfg(), Options{
				Vault:       &replayVault{entries: []vault.Entry{deadVault}},
				ProbedMedia: probed,
			})
			defer s.Close()

			ctx := core.WithIndexerPurpose(t.Context(), core.IndexerPurposePlayback)
			var got *core.Resolution
			var err error
			go func() {
				got, err = s.RecheckPreparedAuto(ctx, core.ResolveRequest{Title: title, Client: mobileCaps()},
					&core.Resolution{Release: hdVaultRel, NZB: []byte("stored-payload"), HealthVerified: true})
			}()
			synctest.Wait()
			if got != nil || err != nil {
				t.Fatalf("started dead vault prepared release before live search: %+v, %v", got, err)
			}
			close(finish)
			synctest.Wait()
			if err != nil || got == nil || got.Release.ID != liveRel.ID {
				t.Fatalf("after live search got %+v, %v; want %q", got, err, liveRel.ID)
			}
		})
	})

	t.Run("debrid payload validates expiry and provider allowlist", func(t *testing.T) {
		clock := &fakeClock{t: time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)}
		debridRel := withParsed(core.Release{
			ID: "debrid-hd", Protocol: core.ProtocolTorrent,
			Name: "Dune.2021.1080p.BluRay.x264-DEBRID", Size: 12000 << 20,
			InfoHash:     "0123456789abcdef0123456789abcdef01234567",
			DebridCached: []string{config.DebridRealDebrid},
		})
		mkPayload := func(exp time.Time) []byte {
			return (debrid.Payload{
				Provider: "rd-1",
				Kind:     config.DebridRealDebrid,
				InfoHash: debridRel.InfoHash,
				Path:     "Dune.2021.mkv",
				Size:     debridRel.Size,
				URL:      "https://cdn.example.invalid/dune.mkv",
				Expires:  exp,
			}).Encode()
		}

		// Fresh link starts immediately with zero health-check network calls.
		synctest.Test(t, func(t *testing.T) {
			finish := make(chan struct{})
			defer close(finish)
			hc := &readyCountingHealth{ok: true}
			ix := &gatedReadyIndexer{finish: finish, fakeIndexer: fakeIndexer{releases: []core.Release{liveRel}}}
			s := New(ix, hc, nil, testCfg(), Options{Now: clock.now, ProbedMedia: probed})
			defer s.Close()

			ctx := core.WithIndexerPurpose(t.Context(), core.IndexerPurposePlayback)
			res, err := s.RecheckPreparedAuto(ctx, core.ResolveRequest{Title: title, Client: mobileCaps()},
				&core.Resolution{Release: debridRel, NZB: mkPayload(clock.now().Add(time.Hour)), HealthVerified: true})
			if err != nil || res == nil || res.Release.ID != debridRel.ID {
				t.Fatalf("fresh debrid prepared release got %+v, %v; want %q", res, err, debridRel.ID)
			}
			if got := hc.calls.Load(); got != 0 {
				t.Fatalf("fresh debrid link invoked health checker %d times, want 0", got)
			}
		})

		// Expired link must check health and reject when unhealthy.
		synctest.Test(t, func(t *testing.T) {
			finish := make(chan struct{})
			hc := &readyCountingHealth{ok: false, err: core.ErrSourceUnavailable}
			ix := &gatedReadyIndexer{finish: finish, fakeIndexer: fakeIndexer{releases: []core.Release{liveRel}}}
			s := New(ix, hc, nil, testCfg(), Options{Now: clock.now, ProbedMedia: probed})
			defer s.Close()

			ctx := core.WithIndexerPurpose(t.Context(), core.IndexerPurposePlayback)
			var got *core.Resolution
			var err error
			go func() {
				got, err = s.RecheckPreparedAuto(ctx, core.ResolveRequest{Title: title, Client: mobileCaps()},
					&core.Resolution{Release: debridRel, NZB: mkPayload(clock.now().Add(-time.Minute)), HealthVerified: true})
			}()
			synctest.Wait()
			if got != nil || err != nil {
				t.Fatalf("expired unhealthy debrid release fast-started: %+v, %v", got, err)
			}
			if hc.calls.Load() == 0 {
				t.Fatal("expired debrid link did not run health verification")
			}
			close(finish)
			synctest.Wait()
		})

		// Disabled debrid kind is rejected even when unexpired.
		config.SetDebridKindAllowedFunc(func(kind string) bool { return kind != config.DebridRealDebrid })
		t.Cleanup(func() { config.SetDebridKindAllowedFunc(nil) })
		synctest.Test(t, func(t *testing.T) {
			finish := make(chan struct{})
			hc := &readyCountingHealth{ok: true}
			ix := &gatedReadyIndexer{finish: finish, fakeIndexer: fakeIndexer{releases: []core.Release{liveRel}}}
			s := New(ix, hc, nil, testCfg(), Options{Now: clock.now, ProbedMedia: probed})
			defer s.Close()

			ctx := core.WithIndexerPurpose(t.Context(), core.IndexerPurposePlayback)
			var got *core.Resolution
			var err error
			go func() {
				got, err = s.RecheckPreparedAuto(ctx, core.ResolveRequest{Title: title, Client: mobileCaps()},
					&core.Resolution{Release: debridRel, NZB: mkPayload(clock.now().Add(time.Hour)), HealthVerified: true})
			}()
			synctest.Wait()
			if got != nil || err != nil {
				t.Fatalf("disabled debrid provider fast-started: %+v, %v", got, err)
			}
			close(finish)
			synctest.Wait()
		})
	})

	t.Run("empty prepared payload does not bypass mobile cold cache", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			finish := make(chan struct{})
			ix := &gatedReadyIndexer{finish: finish, fakeIndexer: fakeIndexer{releases: []core.Release{liveRel}}}
			s := New(ix, fakeHealth{}, nil, testCfg(), Options{
				Vault:       &replayVault{entries: []vault.Entry{hdVault}},
				ProbedMedia: probed,
			})
			defer s.Close()

			ctx := core.WithIndexerPurpose(t.Context(), core.IndexerPurposePlayback)
			var got *core.Resolution
			var err error
			go func() {
				got, err = s.RecheckPreparedAuto(ctx, core.ResolveRequest{Title: title, Client: mobileCaps()},
					&core.Resolution{Release: dv, NZB: nil, HealthVerified: true})
			}()
			synctest.Wait()
			if got != nil || err != nil {
				t.Fatalf("empty prepared payload bypassed mobile cold cache: %+v, %v", got, err)
			}
			close(finish)
			synctest.Wait()
		})
	})
}

func TestPreferredPinBeatsPreparedAutoAndCachedDiscovery(t *testing.T) {
	ctx := core.WithIndexerPurpose(t.Context(), core.IndexerPurposePlayback)
	s := New(&fakeIndexer{releases: movieReleases()}, fakeHealth{}, nil, testCfg(), Options{
		ProbedMedia: func(core.Release) (core.MediaInfo, bool) {
			return core.MediaInfo{Streams: []core.StreamInfo{{Type: "video", Codec: "h264", Height: 1080}}}, true
		},
	})
	defer s.Close()
	pin := preferRelease(t, s, "sd720", true)
	prepared, ok := s.LookupRelease("hd")
	if !ok {
		t.Fatal("missing cached alternative")
	}
	for _, protocol := range []string{"plex", "jellyfin", "vela"} {
		t.Run(protocol, func(t *testing.T) {
			caps := webCaps()
			caps.Protocol = core.Protocol(protocol)
			res, err := s.RecheckPreparedAuto(ctx, core.ResolveRequest{Title: matrixTitle(), Client: caps},
				&core.Resolution{Release: prepared, NZB: []byte("ready"), HealthVerified: true})
			if err != nil || res == nil || res.Release.ID != pin.Release.ID {
				t.Fatalf("Auto played earlier source instead of pin: %+v %v", res, err)
			}
		})
	}
}

func TestPreparedAutoChecksHigherRankedCachedTier(t *testing.T) {
	title := matrixTitle()
	releases := movieReleases()
	prepared := withParsed(releases[1])
	s := New(&fakeIndexer{releases: releases}, fakeHealth{}, nil, testCfg(), Options{
		ProbedMedia: func(r core.Release) (core.MediaInfo, bool) {
			if r.ID != prepared.ID {
				return core.MediaInfo{}, false
			}
			return core.MediaInfo{Streams: []core.StreamInfo{
				{Type: "video", Codec: "h264", Width: 1920, Height: 1080},
			}}, true
		},
	})
	defer s.Close()
	ctx := core.WithIndexerPurpose(t.Context(), core.IndexerPurposePlayback)
	s.rememberSearchResults(searchRequestFor(title), releases)
	res, err := s.RecheckPreparedAuto(ctx, core.ResolveRequest{Title: title, Client: appleTVCaps()},
		&core.Resolution{Title: title.Key, Release: prepared, NZB: []byte("prepared"), HealthVerified: true})
	if err != nil || res == nil || res.Release.ID != "uhd" || !res.HealthVerified {
		t.Fatalf("Auto did not check and pick UHD: %+v, %v", res, err)
	}
}
