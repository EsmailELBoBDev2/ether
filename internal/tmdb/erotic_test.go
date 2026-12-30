package tmdb

import (
	"strconv"
	"testing"
)

func TestEroticDiscoverParams(t *testing.T) {
	for _, on := range []bool{false, true} {
		for _, tv := range []bool{false, true} {
			q := DiscoverParams{IncludeSoftcore: on}.values(tv)
			if q.Get("include_adult") != "false" || q.Get("include_softcore") != strconv.FormatBool(on) {
				t.Errorf("unexpected discovery params %v", q)
			}
		}
	}
}
