package catalog

import (
	"slices"
	"testing"

	"github.com/braedonsaunders/ether/internal/core"
)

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
