package releaseparse

import (
	"testing"

	"github.com/braedonsaunders/ether/internal/core"
)

func TestRussianSeriesYearConfirmation(t *testing.T) {
	for _, tc := range []struct {
		name string
		want int
	}{
		{"Сериал / Сезон 2 / 1991-1992 / WEB", 1991},
		{"Сериал / Сезон 2 [1991-1992, США, WEB]", 1991},
		{"Сериал / Сезон 2 [1992, США, WEB]", 0},
		{"Сериал / Сезон 2 [1991 WEB]", 0},
		{"Сериал / Сезон 2 [Group 1991, WEB]", 0},
		{"Сериал / Сезон 2 [1080, 2160, WEB]", 0},
		{"Сериал / Сезон 2 [1991-1980, WEB]", 0},
		{"Сериал (1980) Сезон 2 [1991, США]", 1980},
		{"1917 / Сезон 2 [1991, США]", 1917},
		{"Series S02 [1991, US]", 0},
	} {
		r := core.Release{Name: tc.name, Info: Parse(tc.name)}
		if got := EpisodeSeriesYearFor(&r, 1991); got != tc.want {
			t.Errorf("%s: got %d, want %d", tc.name, got, tc.want)
		}
	}
}
