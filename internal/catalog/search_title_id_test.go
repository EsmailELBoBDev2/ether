package catalog

import (
	"testing"

	"github.com/braedonsaunders/ether/internal/core"
)

func TestParseSearchTitleIDForms(t *testing.T) {
	for _, tc := range []struct {
		query string
		want  searchTitleID
	}{
		{"tt0103775", searchTitleID{imdb: "tt0103775"}},
		{"tmdb:tv:43798", searchTitleID{tmdb: 43798, typ: core.TypeShow}},
		{"https://www.themoviedb.org/tv/43798-bastard", searchTitleID{tmdb: 43798, typ: core.TypeShow}},
		{"tvdb:78922", searchTitleID{tvdb: 78922, typ: core.TypeShow}},
		{"https://thetvdb.com/dereferrer/series/78922", searchTitleID{tvdb: 78922, typ: core.TypeShow}},
		{"https://thetvdb.com/?tab=series&id=78922", searchTitleID{tvdb: 78922, typ: core.TypeShow}},
		{"thetvdb.com/series/bastard", searchTitleID{}},
		{"anilist:5114", searchTitleID{anime: "anilist", animeID: 5114}},
		{"MAL:5114", searchTitleID{anime: "mal", animeID: 5114}},
		{"https://anilist.co/anime/5114/Fullmetal-Alchemist-Brotherhood/", searchTitleID{anime: "anilist", animeID: 5114}},
		{"https://myanimelist.net/anime/5114/Fullmetal_Alchemist__Brotherhood", searchTitleID{anime: "mal", animeID: 5114}},
		{"https://anidb.net/anime/6107", searchTitleID{anime: "anidb", animeID: 6107}},
		{"anidb.net/a6107", searchTitleID{anime: "anidb", animeID: 6107}},
		{"https://kitsu.app/anime/3936", searchTitleID{anime: "kitsu", animeID: 3936}},
		{"https://kitsu.io/anime/fullmetal-alchemist-brotherhood", searchTitleID{}},
		{"anilist:0", searchTitleID{}},
		{"tvdb:abc", searchTitleID{}},
		{"bastard", searchTitleID{}},
		{"anilist.co/user", searchTitleID{}},
	} {
		if got := parseSearchTitleID(tc.query); got != tc.want {
			t.Errorf("parseSearchTitleID(%q) = %+v, want %+v", tc.query, got, tc.want)
		}
	}
}
