package livetv

import (
	"errors"
	"slices"
	"testing"
	"time"
)

// Once the owner has put a channel's inputs in order, playback follows it. Only
// an input that is failing now steps back, and it returns to its place.
func TestPlaybackFollowsTheOwnersInputOrder(t *testing.T) {
	now := time.Date(2026, 12, 22, 20, 0, 0, 0, time.UTC)
	ctx := t.Context()
	s := testService(t, Options{Now: func() time.Time { return now }})
	playlist := func(hd string) Source {
		return Source{ID: "src", Name: "Provider", Playlist: "#EXTM3U\n#EXTINF:-1 tvg-id=\"news.us\" tvg-chno=\"5\",News\n" + hd + "\n"}
	}
	if _, err := s.ImportSource(ctx, playlist("https://a.invalid/hd.ts")); err != nil {
		t.Fatal(err)
	}
	all, err := s.Channels(ctx)
	if err != nil || len(all) != 1 {
		t.Fatalf("%d channels, %v", len(all), err)
	}
	c := all[0]
	hd := c.StreamSources[0]
	fhd := StreamSource{ID: "fhd", Name: "FHD", URL: "https://b.invalid/fhd.ts", Enabled: true}
	sd := StreamSource{ID: "sd", Name: "SD", URL: "https://b.invalid/sd.ts", Enabled: true}
	order := func(want ...string) {
		t.Helper()
		c, err := s.Channel(ctx, c.ID)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, src := range s.orderedSourceCandidates(c) {
			got = append(got, src.URL)
		}
		if !slices.Equal(got, want) {
			t.Errorf("playback order %v, want %v", got, want)
		}
	}
	s.recordSourceHealth(c.ID, hd, nil, true) // the HD input has played

	c.StreamSources = []StreamSource{fhd, hd, sd}
	for i := range c.StreamSources {
		c.StreamSources[i].Priority = i
	}
	if c, err = s.SaveChannel(ctx, c); err != nil {
		t.Fatal(err)
	}
	order(fhd.URL, hd.URL, sd.URL)
	now = now.Add(time.Minute)
	s.recordSourceHealth(c.ID, sd, nil, true) // played last
	order(fhd.URL, hd.URL, sd.URL)

	s.recordSourceHealth(c.ID, fhd, errors.New("refused"), false)
	order(hd.URL, sd.URL, fhd.URL)
	now = now.Add(time.Minute) // its pause is over, but nothing says that it works
	order(hd.URL, sd.URL, fhd.URL)
	s.recordSourceHealth(c.ID, fhd, nil, false)
	order(fhd.URL, hd.URL, sd.URL)

	// Inputs of a provider with a stream limit are not checked in the background.
	// A failure long ago must not keep one back for good.
	s.recordSourceHealth(c.ID, fhd, errors.New("refused"), false)
	now = now.Add(20 * time.Minute)
	order(fhd.URL, hd.URL, sd.URL)

	for _, url := range []string{hd.URL, "https://a.invalid/hd-new.ts"} {
		if _, err := s.ImportSource(ctx, playlist(url)); err != nil {
			t.Fatal(err)
		}
		order(fhd.URL, url, sd.URL)
	}
}
