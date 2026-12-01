package resolver

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/releaseparse"
)

func TestDiscReleaseOfferMarkers(t *testing.T) {
	for name, want := range map[string]string{
		"Shrek.2.2004.WIDESCREEN.NTSC.USA.DVD9-AndreMor":                              "dvd",
		"Spirited.Away.2001.FULLSCREEN.DISC2.RERELEASE.REPACK.NTSC.USA.DVD5-AndreMor": "dvd",
		"Hans.Zimmer.Live.in.Prague.2017.2160p.COMPLETE.UHD.BLURAY-SNTN":              "bluray",
		"Zootopia.2.2025.COMPLETE.UHD.BLURAY-TMT":                                     "bluray",
		"Movie.2001.2160p.UHD.BLURAY.REMUX":                                           "",
		"Movie.2001.DVDRip":                                                           "",
	} {
		if got := releaseparse.DiscBackupFormat(name); got != want {
			t.Errorf("%s => %q, want %q", name, got, want)
		}
	}
}

func TestDiscVariantsReturnsBeforeSlowIndexer(t *testing.T) {
	disc := withParsed(core.Release{
		ID: "disc", Indexer: "gated-stream", Name: "The.Signal.1999.1080p.COMPLETE.BLURAY-FAST",
		Size: 25 << 30, PubDate: time.Now().Add(-time.Hour), NZBURL: "https://example.invalid/disc",
	})
	idx := &gatedStreamIndexer{batch1: []core.Release{disc}, batch1Sent: make(chan struct{}), releaseSlow: make(chan struct{})}
	svc := New(idx, fakeHealth{}, nil, testCfg(), Options{})
	defer svc.Close()
	defer close(idx.releaseSlow)
	title := matrixTitle()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	req := core.ResolveRequest{Title: title, Client: appleTVCaps()}
	got, err := svc.DiscVariants(ctx, req, disc.ID, nil)
	if err != nil || !slices.ContainsFunc(got, func(v core.ReleaseVariant) bool {
		return v.DiscFormat == "bluray" && v.Release.ID == disc.ID
	}) {
		t.Fatalf("eligible disc did not return while slow indexer was blocked: %v, %v", got, err)
	}
	if _, cached := svc.peekSearchCache(searchCacheKey(svc.searchRequest(ctx, title))); cached {
		t.Fatal("partial discovery was cached as a full response")
	}
	req.Prefer, req.PreferredOnly = disc.ID, true
	resolved, err := svc.Resolve(core.WithDiscNavigation(ctx), req)
	if err != nil || resolved == nil || resolved.Release.ID != disc.ID {
		t.Fatalf("selected disc could not resolve with indexer still blocked: %v, %v", resolved, err)
	}
}

func TestDiscVariantsKeepsFirstEligibleArrivalAheadOfQualityRanking(t *testing.T) {
	dvd := withParsed(core.Release{
		ID: "dvd", Indexer: "gated-stream", Name: "The.Signal.1999.WIDESCREEN.NTSC.USA.DVD9-FIRST",
		Size: 7 << 30, PubDate: time.Now().Add(-time.Hour), NZBURL: "https://example.invalid/dvd",
	})
	bluray := withParsed(core.Release{
		ID: "bluray", Indexer: "gated-stream", Name: "The.Signal.1999.1080p.COMPLETE.BLURAY-SECOND",
		Size: 25 << 30, PubDate: time.Now().Add(-time.Hour), NZBURL: "https://example.invalid/bluray",
	})
	for _, tc := range []struct {
		name string
		in   []core.Release
		want string
	}{
		{name: "dvd arrives first", in: []core.Release{dvd, bluray}, want: dvd.ID},
		{name: "bluray arrives first", in: []core.Release{bluray, dvd}, want: bluray.ID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			idx := &gatedStreamIndexer{batch1: tc.in, batch1Sent: make(chan struct{}), releaseSlow: make(chan struct{})}
			svc := New(idx, fakeHealth{}, nil, testCfg(), Options{})
			defer svc.Close()
			defer close(idx.releaseSlow)
			started := time.Now()
			got, err := svc.DiscVariants(t.Context(), core.ResolveRequest{Title: matrixTitle(), Client: appleTVCaps()}, "", nil)
			elapsed := time.Since(started)
			if err != nil || len(got) == 0 || got[0].DiscFormat == "" || got[0].Release.ID != tc.want {
				t.Fatalf("DiscVariants first = %+v, err=%v; want %s", got, err, tc.want)
			}
			if elapsed > 2*time.Second {
				t.Fatalf("progressive disc offer took %v", elapsed)
			}
			t.Logf("progressive first eligible offer in %v", elapsed)
		})
	}
}

func TestLocalVersionSlotsMergeDiscOfferFromLiveDiscovery(t *testing.T) {
	svc := New(&fakeIndexer{}, fakeHealth{}, nil, testCfg(), Options{})
	defer svc.Close()
	title := matrixTitle()
	title.Title, title.Year = "Shrek 2", 2004
	req := core.ResolveRequest{Title: title, Client: appleTVCaps()}
	req.Client.Protocol = "vela"
	search := searchRequestFor(title)
	normal := withParsed(core.Release{
		ID: "normal", Name: "Shrek.2.2004.720p.BluRay.x264-NORMAL", Size: 4 << 30,
	})
	svc.storeSearchCache(search, []core.Release{normal})
	warm, err := svc.VersionSlots(t.Context(), req, core.MaxVariants, true)
	if err != nil || len(warm) == 0 || warm[0].Release.ID == warm[0].ID {
		t.Fatalf("prime concrete detail snapshot: %+v, %v", warm, err)
	}
	disc := withParsed(core.Release{
		ID: "disc", Name: "Shrek.2.2004.WIDESCREEN.NTSC.USA.DVD9-AndreMor", Size: 7 << 30,
	})
	live := svc.beginLiveSearch(search)
	live.add(svc, []core.Release{disc})
	defer svc.finishLiveSearch(live, nil)
	if current := svc.currentDiscVariants(t.Context(), req, core.MaxVariants); !slices.ContainsFunc(current, func(v core.ReleaseVariant) bool {
		return v.Release.ID == disc.ID && v.DiscFormat == "dvd"
	}) {
		t.Fatalf("live disc offer was not eligible: %+v (live=%+v)", current, svc.peekLiveSearch(searchCacheKey(search)))
	}
	got, err := svc.VersionSlots(core.WithLocalResponse(t.Context()), req, core.MaxVariants, true)
	if err != nil || !slices.ContainsFunc(got, func(v core.ReleaseVariant) bool {
		return v.Release.ID == disc.ID && v.DiscFormat == "dvd"
	}) {
		t.Fatalf("local detail hid live disc offer: %+v, %v", got, err)
	}
}

func TestCompleteBluRayIsAMovieRelease(t *testing.T) {
	const name = "Hans.Zimmer.Live.in.Prague.2017.2160p.COMPLETE.UHD.BLURAY-SNTN"
	info := releaseparse.Parse(name)
	if info.FullSeason {
		t.Fatal("complete disc marked as a season pack")
	}
	info.FullSeason = true // metadata cached by the older parser
	rel := core.Release{Name: name, Info: info}
	title := &core.Title{Type: core.TypeMovie, Title: "Hans Zimmer Live in Prague", Year: 2017}
	req := core.SearchRequest{Title: title.Title, Year: title.Year}
	if reason := rejectIdentity(rel, title, req, "en"); reason != "" {
		t.Fatalf("cached complete disc rejected: %s", reason)
	}
	rel.Info.Seasons = []int{1}
	if reason := rejectIdentity(rel, title, req, "en"); reason != "episode release for a movie request" {
		t.Fatalf("season disc unexpectedly accepted: %s", reason)
	}
}
