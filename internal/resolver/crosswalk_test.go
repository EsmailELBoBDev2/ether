package resolver

import (
	"slices"
	"testing"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/releaseparse"
)

func TestCrosswalkRequiresEvidenceForAnOverlappingNumber(t *testing.T) {
	display := core.EpisodeNumber{Season: 2, Episode: 1}
	scene := core.EpisodeNumber{Season: 1, Episode: 2}
	req := core.SearchRequest{
		Type: core.TypeEpisode, Season: display.Season, Episode: display.Episode,
		ReleaseAliases: []core.EpisodeNumber{scene},
		EpisodeCrosswalk: &core.EpisodeCrosswalkMatch{
			Safe: []core.EpisodeNumber{display}, Possible: []core.EpisodeNumber{scene, display},
			Title: "The Sea Dragons", ExpectedDate: "2011-01-01",
		},
	}
	if numbers := core.EpisodeSearchNumbers(req); !slices.Equal(numbers, []core.EpisodeNumber{scene, display}) {
		t.Fatalf("query order = %v", numbers)
	}
	for _, tc := range []struct {
		name string
		want bool
	}{
		{"Octonauts.S01E02.1080p.WEB-DL", false},
		{"Octonauts.S01E02.The.Sea.Dragons.1080p.WEB-DL", true},
		{"Octonauts.S01E02.The.Lost.Reef.1080p.WEB-DL", false},
		{"Octonauts.S02E01.1080p.WEB-DL", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := core.Release{Name: tc.name, Info: releaseparse.Parse(tc.name)}
			if got := crosswalkEpisodeMatches(r, req); got != tc.want {
				t.Fatalf("match = %t, want %t", got, tc.want)
			}
		})
	}
	numbers, needsEvidence := crosswalkPackNumbers(core.ReleaseInfo{FullSeason: true, Seasons: []int{1}}, req)
	if len(numbers) != 1 || numbers[0] != scene || !needsEvidence {
		t.Fatalf("pack targets = %v, requires evidence = %t", numbers, needsEvidence)
	}
}
