package resolver

import (
	"slices"
	"testing"

	"github.com/braedonsaunders/ether/internal/core"
)

// A season pack's target knows the show's titles, also when it comes back from
// a cache, and does not carry them as evidence.
func TestSeasonPackTargetKnowsTheShowsTitles(t *testing.T) {
	req := core.SearchRequest{Type: core.TypeEpisode, Title: "Copper Harbor", AlternativeTitles: []string{"Kupferhafen"}, Season: 1, Episode: 3}
	rel := core.Release{ID: "pack", Name: "Copper.Harbor.S01.1080p", Protocol: core.ProtocolTorrent, Info: core.ReleaseInfo{FullSeason: true, Seasons: []int{1}}}
	fresh := withTarget(rel, req)
	stored := fresh
	target := *fresh.Target
	target.PackTitles = nil // not stored
	stored.Target = &target
	for _, got := range []core.Release{fresh, withTarget(stored, req)} {
		if !slices.Contains(got.Target.PackTitles, "Copper Harbor") || !slices.Contains(got.Target.PackTitles, "Kupferhafen") || len(got.Target.ShowTitles) != 0 {
			t.Fatalf("titles %q, evidence %q", got.Target.PackTitles, got.Target.ShowTitles)
		}
	}
}
