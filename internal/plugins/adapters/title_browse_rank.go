package adapters

import (
	"context"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/libraryfilter"
	"github.com/braedonsaunders/ether/internal/pluginitems"
	"github.com/braedonsaunders/ether/internal/plugins"
)

// RootTitleBrowseRank shares the plugin browse policy and type-to-level
// mapping. Its rows carry only the key and values needed by the union sort.
func (c *KindCatalog) RootTitleBrowseRank(ctx context.Context, lib core.Library, q frontend.ItemQuery, policy libraryfilter.PluginTitlePolicy) (core.TitleBrowseRank, error) {
	if q.PluginTitleFilter == nil {
		q.PluginTitleFilter, q.Filter = core.SplitPluginTitleFilter(q.Filter)
	}
	rec, bq, matched, err := c.browseQuery(ctx, lib, q, "", q.Limit)
	if err != nil || !matched {
		return core.TitleBrowseRank{}, err
	}
	var durationFields []string
	for _, f := range rec.Decl.Fields {
		if f.Type == "duration" {
			durationFields = append(durationFields, f.Key)
		}
	}
	durationFields = append(durationFields, "duration", "runtime", "length")
	levelTypes := make(map[core.MediaType][]string)
	levels := rec.Decl.Levels
	if len(levels) == 0 {
		levels = []plugins.KindLevel{{}}
	}
	for _, level := range levels {
		t := pluginitems.Project(core.KindItem{Key: core.PluginKey(1), Level: level.Key}, rec.Decl, lib.Present)
		if q.MatchesItemTypes(t) && q.AllowsPluginTypeName(string(t.Type), t.MediaClass) {
			levelTypes[t.Type] = append(levelTypes[t.Type], level.Key)
		}
	}
	return c.items.TitleBrowseRank(ctx, bq, q.Sort, durationFields, q.Resumable, pluginitems.TitleRankPolicy{
		Viewer: policy, Decl: rec.Decl, LevelTypes: levelTypes,
	})
}
