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
	rank := pluginTitleRankPolicy(rec, lib, q, policy)
	rank.ViewerID = core.CatalogViewerID(ctx)
	return c.items.TitleBrowseRank(ctx, bq, q.Sort, rank.DurationFields(), q.Resumable, rank)
}

func pluginTitleRankPolicy(rec pluginitems.KindRecord, lib core.Library, q frontend.ItemQuery, policy libraryfilter.PluginTitlePolicy) pluginitems.TitleRankPolicy {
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
	return pluginitems.TitleRankPolicy{Viewer: policy, Decl: rec.Decl, LevelTypes: levelTypes}
}

// PublishViewerShelfAdmission refreshes the stored projection for a policy
// writer. Browse uses the same kind mapping and compiled SQL predicate.
func (c *KindCatalog) PublishViewerShelfAdmission(ctx context.Context, lib core.Library, viewer int64, policy libraryfilter.PluginTitlePolicy) error {
	rec, err := c.kindForLibrary(ctx, lib)
	if err != nil {
		return err
	}
	source, err := c.collectionSourceLibrary(ctx, lib, rec)
	if err != nil {
		return err
	}
	libraryPolicy, err := c.items.LibraryPolicy(ctx, source)
	if err != nil {
		return err
	}
	rank := pluginTitleRankPolicy(rec, lib, frontend.ItemQuery{}, policy)
	rank.LibraryPolicy = libraryPolicy
	return c.items.PublishShelfAdmission(ctx, viewer, rec.LibraryID, rank)
}

// ShelfAdmissionLibraryID returns the indexed source of a plugin-backed view.
func (c *KindCatalog) ShelfAdmissionLibraryID(ctx context.Context, lib core.Library) (core.LibraryID, error) {
	rec, err := c.kindForLibrary(ctx, lib)
	return rec.LibraryID, err
}
