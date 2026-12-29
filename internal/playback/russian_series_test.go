package playback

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
	m := newHarness(t, nil, nil).m
	for _, name := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		t.Run(name, func(t *testing.T) {
			show, year, season := "Darkwing Duck", 1991, 2
			if strings.Contains(name, "Bluey") {
				show, year, season = "Bluey", 2018, 1
			}
			title := &core.Title{Type: core.TypeEpisode, ShowTitle: show, ShowYear: year, Season: season, Episode: 5, Title: "The Mystery"}
			r := core.Release{ID: "pack", Name: name, Info: releaseparse.Parse(name), Protocol: core.ProtocolTorrent}
			r.Target = &core.ReleaseTarget{ShowYear: year, Season: season, Episode: 5, EpisodeTitle: title.Title}
			if reason := m.releaseIdentityRejection(t.Context(), r, title); reason != "" {
				t.Errorf("playback refused: %s", reason)
			}
		})
	}
}

func TestRussianPackResume(t *testing.T) {
	title := &core.Title{Type: core.TypeEpisode, Season: 2, Episode: 5, AbsoluteEpisode: 70}
	for file, want := range map[string]bool{"05. Начало.mkv": false, "70. Конец.mkv": true, "S02E05.mkv": true, "video.mkv": false} {
		data := []byte(debridPayloadPrefix + `{"path":"` + file + `","target":{"season":2,"episode":5,"absoluteEpisode":70,"throughNumbered":true}}`)
		if payloadMatchesTitle(data, title) != want {
			t.Errorf("resume %q: want match %t", file, want)
		}
	}
}
