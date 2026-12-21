package silo

import (
	"testing"

	"github.com/braedonsaunders/ether/internal/frontend"
)

func TestRollupSeasonsMarksFullyWatchedSeasons(t *testing.T) {
	eps := []frontend.Title{
		{Key: 1, Type: "episode", Season: 1},
		{Key: 2, Type: "episode", Season: 1},
		{Key: 3, Type: "episode", Season: 2},
		{Key: 4, Type: "episode", Season: 2},
	}
	states := map[frontend.RatingKey]frontend.WatchStatus{
		1: {ViewCount: 1}, 2: {ViewCount: 2},
		3: {ViewCount: 1}, 4: {ViewOffset: 60e9},
	}
	got := rollupSeasons(eps, states)
	if got[1]["played"] != true || got[1]["unplayed_count"] != 0 {
		t.Fatalf("season 1 = %v", got[1])
	}
	if got[2]["played"] != false || got[2]["watched_count"] != 1 || got[2]["in_progress_count"] != 1 {
		t.Fatalf("season 2 = %v", got[2])
	}
}
