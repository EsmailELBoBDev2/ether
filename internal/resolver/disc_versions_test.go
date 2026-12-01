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
	got, err := svc.DiscVariants(ctx, req, disc.ID)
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
