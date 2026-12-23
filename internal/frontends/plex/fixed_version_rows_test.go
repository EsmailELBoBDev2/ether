package plex

import (
	"context"
	"encoding/xml"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/playback"
	"github.com/braedonsaunders/ether/internal/resolver"
)

type countingIndexer struct {
	*issue94Indexer
	searches, downloads atomic.Int64
}

func (i *countingIndexer) Search(ctx context.Context, req core.SearchRequest) ([]core.Release, error) {
	i.searches.Add(1)
	return i.issue94Indexer.Search(ctx, req)
}

func (i *countingIndexer) FetchNZB(ctx context.Context, r core.Release) ([]byte, error) {
	i.downloads.Add(1)
	return i.issue94Indexer.FetchNZB(ctx, r)
}

// A film nobody searched yet lists the profile's resolutions in every Plex
// app (#1913). Listing them costs nothing, an app that asks about each of
// them while Auto starts costs nothing either, and a viewer who picks one
// gets that resolution.
func TestPlexListsAndPlaysUnsearchedResolutions(t *testing.T) {
	uhd := mobileSlotRelease("uhd", "Fjord.Harbor.1999.2160p.WEB-DL.H.265.DDP5.1-AAA", 20)
	hd := mobileSlotRelease("hd", "Fjord.Harbor.1999.1080p.WEB-DL.H.264.DDP5.1-BBB", 9)
	sd := mobileSlotRelease("sd", "Fjord.Harbor.1999.720p.WEB-DL.H.264.DDP5.1-CCC", 3)
	for _, client := range []struct {
		name    string
		headers []string
	}{
		{"Plex for Android (Mobile)", []string{"X-Plex-Platform", "Android", "X-Plex-Platform-Version", "16", "X-Plex-Device", "SM-X230", "X-Plex-Model", "gta11pwifi"}},
		{"Plex for Android (TV)", []string{"X-Plex-Platform", "Android", "X-Plex-Platform-Version", "11", "X-Plex-Device", "SHIELD Android TV"}},
		{"Plex Web", []string{"X-Plex-Platform", "Chrome"}},
		{"Plex for iOS", []string{"X-Plex-Platform", "iOS"}},
		{"Plex for Apple TV", []string{"X-Plex-Platform", "tvOS"}},
	} {
		t.Run(client.name, func(t *testing.T) {
			cfg := config.Defaults(t.TempDir())
			cfg.Quality.Default, cfg.Quality.DefaultAway, cfg.Quality.Rules = "hd1080", "", nil
			cfg.Quality.Profiles = []core.QualityProfile{{Name: "hd1080", MaxHeight: 1080}}
			cfg.Resolver.SameQualityAlternatives = 2
			cfg.Resolver.AlternativesPerResolution = true
			cfg.Resolver.OfferHigherVersions = false
			cfg.Cache.DisableSpeculation = true
			cfg.Cache.DetailWarmup = "off"
			indexer := &countingIndexer{issue94Indexer: &issue94Indexer{[]core.Release{uhd, hd, sd}}}
			rs := resolver.New(indexer, nil, nil, cfg, resolver.Options{})
			defer rs.Close()
			f := newFixture(func(d *testServerDeps) {
				setDepsConfig(d, func() config.Config { return cfg })
				d.DisableEnrichment = true
			})
			defer f.srv.Close()
			tr := &issue94Transcoder{newFakeTranscoder(core.Decision{})}
			mgr, err := playback.New(playback.Deps{Catalog: f.catalog, Resolver: rs, Engine: issue94Engine{}, Transcoder: tr,
				SelectProfile: func(c core.ClientCaps, u *core.User, _ string) core.QualityProfile { return rs.ProfileFor(c, u) },
				NativeProbe: func(_ context.Context, source core.MediaSource) (*core.MediaInfo, error) {
					return mobileSlotProbe(source.ReleaseID()), nil
				},
			}, cfg, playback.Options{DataDir: t.TempDir(), SessionSurface: func(string) string { return "" }})
			if err != nil {
				t.Fatal(err)
			}
			defer mgr.Close()
			f.srv.setPlayback(mgr)
			f.srv.setTranscoder(tr)
			f.srv.setVariants(plezySlotVariants{rs, mgr})

			key := fightClub.Key
			path := "/library/metadata/" + key.String()
			ik := playIdentityKey{userID: ownerUser.ID, clientID: "viewer-app", key: key}
			headers := append([]string{"X-Plex-Product", client.name, "X-Plex-Client-Identifier", "viewer-app", "X-Plex-Session-Identifier", "viewer-playback"}, client.headers...)
			rec := f.get(t, path+"?checkFiles=1&includeStreams=1", headers...)
			var body struct {
				Media []mobileSlotMedia `xml:"Video>Media"`
			}
			if err := xml.Unmarshal(rec.Body.Bytes(), &body); err != nil || rec.Code != http.StatusOK {
				t.Fatalf("detail HTTP %d: %v\n%s", rec.Code, err, rec.Body.String())
			}
			issued := f.srv.playIDs.pinned(ik, false, f.srv.now()).variants
			var heights []int
			for i, v := range issued {
				if i == 0 {
					continue
				}
				heights = append(heights, v.Release.Info.Height)
				m := body.Media[i]
				kbps, _ := strconv.Atoi(m.Bitrate)
				if !placeholderSlot(v) || len(m.Part) != 1 || m.Part[0].Key == "" || m.VideoCodec != "" || m.Width != 0 || m.Height != 0 || strings.Contains(client.name, "Android") && kbps <= 0 {
					t.Fatalf("Media[%d] is not a plain resolution row: %+v", i, m)
				}
			}
			if fmt.Sprint(heights) != "[1080 720]" || len(body.Media) != 3 {
				t.Fatalf("%d Media with resolutions %v, want Auto, 1080 and 720:\n%s", len(body.Media), heights, rec.Body.String())
			}
			if indexer.searches.Load() != 0 || indexer.downloads.Load() != 0 {
				t.Fatalf("opening the page searched %d times and fetched %d NZBs", indexer.searches.Load(), indexer.downloads.Load())
			}

			decide := func(index int, session string) (played bool) {
				t.Helper()
				q := url.Values{"path": {path}, "mediaIndex": {strconv.Itoa(index)}, "partIndex": {"0"},
					"mediaID": {fmt.Sprint(body.Media[index].ID)}, "session": {session},
					"protocol": {"hls"}, "directPlay": {"1"}, "directStream": {"1"}}
				if index > 0 {
					q.Set("key", body.Media[index].Part[0].Key)
				}
				rec := f.get(t, "/video/:/transcode/universal/decision?"+q.Encode(), headers...)
				return rec.Code == http.StatusOK && !strings.Contains(rec.Body.String(), `generalDecisionCode="`+strconv.Itoa(codeGeneralError)+`"`)
			}
			if !decide(0, "start") {
				t.Fatal("Auto did not start")
			}
			auto, ok := mgr.SessionFor(ownerUser.ID, "viewer-app", key)
			if !ok || auto.Resolution.Release.ID != "hd" {
				t.Fatalf("Auto = %+v", auto)
			}
			searches, downloads := indexer.searches.Load(), indexer.downloads.Load()
			for i := 1; i < len(issued); i++ {
				if decide(i, "start") {
					t.Fatalf("the question about Media[%d] started it beside Auto", i)
				}
			}
			if indexer.searches.Load() != searches || indexer.downloads.Load() != downloads {
				t.Fatalf("asking about each row searched %d times and fetched %d NZBs", indexer.searches.Load()-searches, indexer.downloads.Load()-downloads)
			}
			if _, playID := f.srv.playIDs.admitted(ik); playID != auto.ID {
				t.Fatalf("asking about each row replaced the starting Auto: %q", playID)
			}
			if ps, ok := mgr.Session(auto.ID); !ok || ps.Liveness == core.SessionLivenessStopped {
				t.Fatal("asking about each row ended the starting Auto")
			}

			// The viewer goes back and picks 720p.
			f.srv.endVersionFlow(t.Context(), ik)
			mgr.Stop(auto.ID)
			if !decide(2, "pick") {
				t.Fatal("the picked 720p version did not play")
			}
			ps, ok := mgr.SessionFor(ownerUser.ID, "viewer-app", key)
			if !ok || ps.Resolution.Release.ID != "sd" {
				t.Fatalf("picked 720p, played %+v", ps)
			}
		})
	}
}
