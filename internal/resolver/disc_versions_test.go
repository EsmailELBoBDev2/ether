package resolver

import "testing"

func TestDiscReleaseOfferMarkers(t *testing.T) {
	for name, want := range map[string]string{
		"Shrek.2.2004.WIDESCREEN.NTSC.USA.DVD9-AndreMor":                              "dvd",
		"Spirited.Away.2001.FULLSCREEN.DISC2.RERELEASE.REPACK.NTSC.USA.DVD5-AndreMor": "dvd",
		"Hans.Zimmer.Live.in.Prague.2017.2160p.COMPLETE.UHD.BLURAY-SNTN":              "bluray",
		"Zootopia.2.2025.COMPLETE.UHD.BLURAY-TMT":                                     "bluray",
		"Movie.2001.2160p.UHD.BLURAY.REMUX":                                           "",
		"Movie.2001.DVDRip":                                                           "",
	} {
		if got := discReleaseFormat(name); got != want {
			t.Errorf("%s => %q, want %q", name, got, want)
		}
	}
}
