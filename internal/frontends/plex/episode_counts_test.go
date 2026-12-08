package plex

import (
	"encoding/json"
	"testing"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/frontends/plex/model"
)

// With plex.hideEpisodeCounts on, shows and seasons go out without
// leafCount and viewedLeafCount, so Plex apps draw no episode count badge.
// Off, the counts are unchanged.
func TestHideEpisodeCountsLeavesCountsOffShowsAndSeasons(t *testing.T) {
	type item struct {
		Type            string `json:"type"`
		LeafCount       *int   `json:"leafCount"`
		ViewedLeafCount *int   `json:"viewedLeafCount"`
	}
	var out struct {
		MediaContainer struct {
			Metadata []item `json:"Metadata"`
		} `json:"MediaContainer"`
	}
	for _, hide := range []bool{false, true} {
		f := newFixture()
		if hide {
			f.srv.mutateHost(func(h *frontend.Host) {
				h.HostConfig = func() config.Config {
					var c config.Config
					c.Plex.HideEpisodeCounts = true
					return c
				}
			})
		}
		f.catalog.titles[breakingBad.Key] = breakingBad
		f.catalog.titles[bbS1.Key] = bbS1
		for _, path := range []string{
			"/library/metadata/" + breakingBad.Key.String(),
			"/library/metadata/" + breakingBad.Key.String() + "/children",
		} {
			rec := f.get(t, path, "Accept", "application/json")
			if rec.Code != 200 {
				t.Fatalf("%s: %d %s", path, rec.Code, rec.Body.String())
			}
			out.MediaContainer.Metadata = nil
			if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
				t.Fatalf("%s: %v", path, err)
			}
			if len(out.MediaContainer.Metadata) == 0 {
				t.Fatalf("%s: no items", path)
			}
			for _, it := range out.MediaContainer.Metadata {
				counted := it.LeafCount != nil || it.ViewedLeafCount != nil
				if hide && counted {
					t.Fatalf("hidden: %s %s still has counts %+v", path, it.Type, it)
				}
				if !hide && it.LeafCount == nil {
					t.Fatalf("shown: %s %s lost leafCount", path, it.Type)
				}
			}
		}
		f.srv.Close()
	}
}

// The filter copies what it changes: a Home build kept in the cache must
// keep its counts for the next request.
func TestWithoutEpisodeCountsLeavesSharedContainerIntact(t *testing.T) {
	n := 5
	mc := &model.MediaContainer{
		Metadata: []model.Metadata{{Type: "show", LeafCount: &n, ViewedLeafCount: &n}, {Type: "episode"}},
		Hub: []model.Hub{
			{Metadata: []model.Metadata{{Type: "movie"}}},
			{Metadata: []model.Metadata{{Type: "season", LeafCount: &n}}},
		},
	}
	got := withoutEpisodeCounts(mc)
	if got == mc {
		t.Fatal("container with counts returned unchanged")
	}
	if got.Metadata[0].LeafCount != nil || got.Metadata[0].ViewedLeafCount != nil || got.Hub[1].Metadata[0].LeafCount != nil {
		t.Fatalf("counts kept: %+v", got)
	}
	if mc.Metadata[0].LeafCount == nil || mc.Hub[1].Metadata[0].LeafCount == nil {
		t.Fatal("shared container modified")
	}
	plain := &model.MediaContainer{Metadata: []model.Metadata{{Type: "movie"}}}
	if withoutEpisodeCounts(plain) != plain {
		t.Fatal("container without counts copied")
	}
}
