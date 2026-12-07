package personalize

import (
	"reflect"
	"testing"

	"github.com/braedonsaunders/ether/internal/core"
)

func TestComposedHomeDedupe(t *testing.T) {
	episode := core.Title{Key: core.EpisodeKey(1, 1, 1), Type: core.TypeEpisode}
	next := core.Title{Key: core.EpisodeKey(1, 1, 2), Type: core.TypeEpisode}
	other := core.Title{Key: core.EpisodeKey(2, 1, 1), Type: core.TypeEpisode}
	movie := core.Title{Key: core.MovieKey(3), Type: core.TypeMovie}
	second := core.Title{Key: core.MovieKey(4), Type: core.TypeMovie}
	row := func(id, kind string, items ...core.Title) core.HomeRow {
		return core.HomeRow{HubID: id, Kind: kind, Items: items, Hub: core.Hub{Items: items, ItemCount: len(items)}}
	}
	for _, availabilityFirst := range []bool{true, false} {
		availability := row("availability.movies", KindNewlyAvailMovies, movie)
		discovery := row("movie.new", KindNewReleases, movie, second)
		rows := []core.HomeRow{
			row("home.ondeck", KindUpNext, episode, next, other),
			row("home.continue", KindContinue, episode),
			availability, discovery,
		}
		if !availabilityFirst {
			rows[2], rows[3] = rows[3], rows[2]
		}
		got := dedupeComposedRows(rows, nil, true)
		if !reflect.DeepEqual(got[0].Items, []core.Title{other}) || got[0].Hub.ItemCount != 1 ||
			!reflect.DeepEqual(got[1].Items, []core.Title{episode}) {
			t.Fatalf("unexpected continuation rows: %v, %v", got[0].Items, got[1].Items)
		}
		if got[2].Items[0].Key != movie.Key || (availabilityFirst && !reflect.DeepEqual(got[3].Items, []core.Title{second})) ||
			(!availabilityFirst && (!got[3].Hidden || len(got[3].Items) != 0)) {
			t.Fatalf("availability first %t: unexpected movie rows", availabilityFirst)
		}
	}
	hidden := row("home.continue", KindContinue, episode)
	hidden.Hidden = true
	whole := row("movie.new", KindNewReleases, movie)
	whole.Look.KeepWhole = true
	got := dedupeComposedRows([]core.HomeRow{hidden, row("home.ondeck", KindUpNext, next),
		row("availability.movies", KindNewlyAvailMovies, movie), whole}, nil, true)
	if len(got[1].Items) != 1 || len(got[3].Items) != 1 {
		t.Fatal("a hidden resume row and a keep-whole row must retain their original behavior")
	}
}
