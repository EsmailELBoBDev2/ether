package plex

import (
	"context"
	"net/http"
	"testing"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontends/plex/model"
)

type movieSearchGUIDs struct {
	lateSearchGUID
	aliases map[core.RatingKey]string
}

func (g *movieSearchGUIDs) CachedMany(_ context.Context, keys []core.RatingKey) map[core.RatingKey]string {
	out := make(map[core.RatingKey]string)
	for _, key := range keys {
		if guid := g.aliases[key]; guid != "" {
			out[key] = guid
		}
	}
	return out
}

func TestPlexMobileSearchReturnsOneMoviePerGUID(t *testing.T) {
	f := newFixture()
	defer f.srv.Close()
	const (
		query     = "avengers%20age%20of%20ultron"
		title     = "Avengers Age of Ultron" // The fake catalog matches literal substrings.
		movieGUID = "plex://movie/fixture-ultron"
		otherGUID = "plex://movie/fixture-ultron-namesake"
	)
	guids := &movieSearchGUIDs{aliases: make(map[core.RatingKey]string)}
	for i := int64(0); i < 8; i++ {
		item := fightClub
		item.Title = title
		item.IDs = core.IDs{TMDB: 998000 + i}
		item.Key = core.MovieKey(item.IDs.TMDB)
		f.catalog.titles[item.Key] = item
		guid := movieGUID
		if i == 7 {
			guid = otherGUID
		}
		guids.aliases[item.Key] = guid
	}
	f.srv.setPlexGUID(guids)

	for _, client := range []struct{ product, platform string }{
		{"Plex for Android (Mobile)", "Android"},
		{"Plex for iOS", "iOS"},
		{"Plex for Amazon FireTV", "Android"},
	} {
		for _, endpoint := range []string{"/hubs/search", "/hubs/search/voice", "/library/search"} {
			contextParams := "&sectionId=1"
			if endpoint == "/library/search" {
				contextParams = "&contentDirectoryID=1&searchTypes=movies,tv,people"
			}
			for _, params := range []string{
				"",
				"&limit=10&includeCollections=1",
				"&limit=30&includeCollections=1&includeExternalMedia=1" + contextParams,
			} {
				path := endpoint + "?query=" + query + params
				t.Run(client.product+"/"+path, func(t *testing.T) {
					rec := f.get(t, path, "Accept", "application/json", "X-Plex-Product", client.product, "X-Plex-Platform", client.platform)
					if rec.Code != http.StatusOK {
						t.Fatalf("status %d: %s", rec.Code, rec.Body)
					}
					mc := decodeJSON(t, rec)
					matches := map[string][]string{}
					count := func(m any, hub string) {
						md, _ := m.(map[string]any)
						if md["type"] == "movie" {
							guid, _ := md["guid"].(string)
							key, _ := md["ratingKey"].(string)
							matches[guid] = append(matches[guid], hub+":"+key)
							if hub != "movie" && hub != "SearchResult" {
								t.Errorf("movie %q appeared in hub %q", guid, hub)
							}
						}
					}
					if endpoint == "/library/search" {
						rows, _ := mc["SearchResult"].([]any)
						for _, row := range rows {
							count(row.(map[string]any)["Metadata"], "SearchResult")
						}
						if mc["size"] != float64(len(rows)) {
							t.Errorf("size = %v, want %d", mc["size"], len(rows))
						}
					} else {
						hubs, _ := mc["Hub"].([]any)
						for _, row := range hubs {
							hub := row.(map[string]any)
							id, _ := hub["hubIdentifier"].(string)
							rows, _ := hub["Metadata"].([]any)
							for _, md := range rows {
								count(md, id)
							}
							if id == "movie" && hub["size"] != float64(len(rows)) {
								t.Errorf("movie hub size = %v, want %d", hub["size"], len(rows))
							}
						}
					}
					if len(matches) != 2 || len(matches[movieGUID]) != 1 || len(matches[otherGUID]) != 1 {
						t.Fatalf("want one movie per GUID, got %v", matches)
					}
				})
			}
		}
	}
}

func TestHubSearchKeepsMovieWithMediaAndDirectoryRows(t *testing.T) {
	const guid = "plex://movie/fixture-ultron"
	hubs := []model.Hub{
		{HubIdentifier: "collection", Size: 2, Directory: []model.Directory{{Title: "Avengers Collection"}},
			Metadata: []model.Metadata{{Type: "movie", GUID: guid, RatingKey: "3"}}},
		{HubIdentifier: "actor", Size: 1, Directory: []model.Directory{{Title: "Actor match"}}},
		{HubIdentifier: "movie", Size: 3, Metadata: []model.Metadata{
			{Type: "movie", GUID: guid, RatingKey: "1", Score: "1.00000"},
			{Type: "movie", GUID: "plex://movie/another", RatingKey: "4", Score: "0.80000"},
			{Type: "movie", GUID: guid, RatingKey: "2", Score: "0.60000", Media: []model.Media{{}}},
		}},
	}
	uniqueHubSearchMovies(hubs)
	if hubs[0].Size != 1 || len(hubs[0].Metadata) != 0 || len(hubs[0].Directory) != 1 || hubs[1].Size != 1 || len(hubs[1].Directory) != 1 {
		t.Fatalf("collection or actor directory changed: %+v", hubs[:2])
	}
	movies := hubs[2].Metadata
	if hubs[2].Size != 2 || len(movies) != 2 || movies[0].RatingKey != "2" || len(movies[0].Media) != 1 || movies[1].RatingKey != "4" {
		t.Fatalf("wanted the copy with media at the original position, got %+v", movies)
	}
	if movies[0].Score != "1.00000" {
		t.Fatalf("original rank score changed: %s", movies[0].Score)
	}
}
