package catalog

import (
	"slices"
	"testing"

	"github.com/braedonsaunders/ether/internal/core"
)

func TestReleaseCrosswalkIdenticalCoordinatesWithoutPairedMetadata(t *testing.T) {
	shown := []core.EpisodeDetail{
		{Season: 1, Episode: 1, Title: "Episode 1", AirDate: "2026-07-08"},
		{Season: 1, Episode: 2, Title: "Episode 2", AirDate: "2026-07-08"},
	}
	scene := []core.EpisodeDetail{
		{Season: 1, Episode: 1, Title: "Серия 1", AirDate: "2026-07-07"},
		{Season: 1, Episode: 2, Title: "Серия 2"},
	}
	walk := buildReleaseCrosswalk(shown, scene, true)
	if walk.Different || len(walk.Episodes) != len(shown) {
		t.Fatalf("expected identical numbering, got %+v", walk)
	}
	for _, row := range walk.Episodes {
		if row.Scene != row.Number {
			t.Errorf("episode %v paired with %v", row.Number, row.Scene)
		}
	}

	scene[1].Title = shown[0].Title
	walk = buildReleaseCrosswalk(shown, scene, true)
	if !walk.Different || walk.Episodes[0].Scene != numberOf(scene[1]) {
		t.Fatalf("matching title should preserve the remap, got %+v", walk)
	}
}

func TestReleaseCrosswalkRenumberedEpisode(t *testing.T) {
	scene := []core.EpisodeDetail{
		{Season: 1, Episode: 1, Title: "The Lost Reef", AirDate: "2011-01-01"},
		{Season: 1, Episode: 2, Title: "The Sea Dragons", AirDate: "2011-01-01"},
	}
	shown := []core.EpisodeDetail{
		{Season: 1, Episode: 2, Title: "The Lost Reef", AirDate: "2011-01-01"},
		{Season: 2, Episode: 1, Title: "The Sea Dragons", AirDate: "2011-01-01"},
		{Season: 2, Episode: 2, Title: "The Hidden Lagoon", AirDate: "2011-01-02"},
	}
	walk := buildReleaseCrosswalk(shown, scene, true)
	n := walk.numbering(core.SearchRequest{Season: 2, Episode: 1})
	wantScene := core.EpisodeNumber{Season: 1, Episode: 2}
	wantDisplay := core.EpisodeNumber{Season: 2, Episode: 1}
	if !slices.Equal(n.Aliases, []core.EpisodeNumber{wantScene}) || n.Crosswalk == nil {
		t.Fatalf("numbering = %+v", n)
	}
	if !slices.Equal(n.Crosswalk.Safe, []core.EpisodeNumber{wantDisplay}) {
		t.Fatalf("safe numbers = %v", n.Crosswalk.Safe)
	}
	if n.Crosswalk.AirDate != "" || n.Crosswalk.Title != "The Sea Dragons" {
		t.Fatalf("episode evidence = %+v", n.Crosswalk)
	}
	if !slices.Equal(n.PackTargets, []core.EpisodeNumber{wantDisplay}) {
		t.Fatalf("safe pack targets = %v", n.PackTargets)
	}
}

func TestReleaseCrosswalkUsesTVDBIdentityAcrossOrders(t *testing.T) {
	shown := []core.EpisodeDetail{{Season: 1, Episode: 42, IDs: core.IDs{TVDB: 100}}}
	scene := []core.EpisodeDetail{{Season: 3, Episode: 8, IDs: core.IDs{TVDB: 100}}}
	numbering := buildReleaseCrosswalk(shown, scene, false).numbering(core.SearchRequest{Season: 1, Episode: 42})
	if !slices.Equal(numbering.Aliases, []core.EpisodeNumber{{Season: 3, Episode: 8}}) {
		t.Fatalf("aliases = %v", numbering.Aliases)
	}
}
