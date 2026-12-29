package resolver

import (
	"os"
	"strings"
	"testing"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/releaseparse"
)

func TestRussianSeriesPacks(t *testing.T) {
	data, err := os.ReadFile("../releaseparse/testdata/russian_series.txt")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		t.Run(name, func(t *testing.T) {
			show, year, season := "Darkwing Duck", 1991, 2
			if strings.Contains(name, "Bluey") {
				show, year, season = "Bluey", 2018, 1
			}
			title := &core.Title{Type: core.TypeEpisode, ShowTitle: show, ShowYear: year, Season: season, Episode: 5, Title: "The Mystery"}
			r := core.Release{ID: "pack", Name: name, Info: releaseparse.Parse(name), Protocol: core.ProtocolTorrent}
			req := core.SearchRequest{Type: core.TypeEpisode, Title: show, Year: year, Season: season, Episode: 5, EpisodeTitle: title.Title}
			reason := rejectIdentity(r, title, req, "")
			if proof := (localIdentity{}).proofAfterCheck(r, title, req, reason); reason != "" || proof != proofYear {
				t.Errorf("reason=%q proof=%v title=%q seasons=%v year=%d", reason, proof, r.Info.Title, r.Info.Seasons, r.Info.Year)
			}
			if target := withTarget(r, req).Target; target == nil || target.Season != season || target.Episode != 5 {
				t.Error("missing episode target")
			}
		})
	}
}
