package resolver

import (
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/releaseparse"
	"testing"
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
