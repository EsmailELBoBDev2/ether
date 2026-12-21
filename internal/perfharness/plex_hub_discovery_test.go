package perfharness

import (
	"net/url"
	"testing"
)

func TestDiscoverStockedPlexHubReplacesGlobalHomeLinks(t *testing.T) {
	vars := map[string]string{"movieSection": "7"}
	discoverPlexHubMore(vars, []byte(`{"MediaContainer":{"Hub":[
		{"hubIdentifier":"plugin:8:latest","key":"/hubs/items/plugin:8:latest","more":true}
	]}}`))
	if vars["hubMore"] == "" || vars["hubMoreP2"] == "" {
		t.Fatal("global Home should have supplied both initial page links")
	}

	DiscoverStockedPlexHub(vars, []byte(`{"MediaContainer":{"Hub":[
		{"hubIdentifier":"movie.newreleases","key":"/hubs/items/movie.newreleases","more":true},
		{"hubIdentifier":"movie.recentlyadded.7","key":"/library/sections/7/all?sort=addedAt:desc&X-Plex-Container-Start=12&X-Plex-Container-Size=12","more":true},
		{"hubIdentifier":"movie.toprated.genre.drama","key":"/hubs/items/movie.toprated.genre.drama","more":true}
	]}}`))
	for variable, start := range map[string]string{"hubMore": "0", "hubMoreP2": "24"} {
		page, err := url.Parse(vars[variable])
		if err != nil {
			t.Fatalf("%s: %v", variable, err)
		}
		query := page.Query()
		if page.Path != "/library/sections/7/all" || query.Get("sort") != "addedAt:desc" ||
			query.Get("X-Plex-Container-Start") != start || query.Get("X-Plex-Container-Size") != "24" {
			t.Errorf("%s = %q, want section 7's Recently Added page at offset %s with 24 items", variable, page, start)
		}
	}
	if got := vars["movieGenreHub"]; got != "movie.toprated.genre.drama" {
		t.Errorf("movieGenreHub = %q, want the advertised genre shelf", got)
	}
}
