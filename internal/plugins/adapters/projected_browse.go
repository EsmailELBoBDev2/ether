package adapters

import (
	"context"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/libraryfilter"
	"github.com/braedonsaunders/ether/internal/pluginitems"
)

func (c *KindCatalog) ProjectedBrowsePredicate(ctx context.Context, lib core.Library, q frontend.ItemQuery, policy *libraryfilter.Filter, oldest, upcoming time.Time) (string, []any, bool) {
	rec, err := c.kindForLibrary(ctx, lib)
	if err != nil || len(rec.Decl.Levels) != 1 {
		return "", nil, false
	}
	typ := pluginitems.Project(core.KindItem{Level: rec.Decl.Levels[0].Key}, rec.Decl, lib.Present).Type
	keys := []string{}
	for _, f := range rec.Decl.Fields {
		switch f.Key {
		case "genre", "genres", "tags", "tag":
			if !f.Indexed || (f.Type != "string" && f.Type != "strings" && f.Type != "enum") {
				return c.items.ProjectedBrowseVisibility(policy, typ, nil, oldest, upcoming)
			}
			keys = append(keys, f.Key)
		}
	}
	if len(keys) == 0 && len(rec.Decl.Browse.Facets) > 0 {
		keys = nil // The projector may use additional facets as genres.
	}
	return c.items.ProjectedBrowseVisibility(policy, typ, keys, oldest, upcoming)
}

// PluginLibraryReleaseBoundary also scopes plugin-backed collections to the
// store that supplies their items.
func (c *KindCatalog) PluginLibraryReleaseBoundary(ctx context.Context, lib core.Library, oldest, upcoming time.Time) (int64, int64, error) {
	rec, err := c.kindForLibrary(ctx, lib)
	if err != nil {
		return 0, 0, err
	}
	return c.items.PluginBrowseReleaseBoundary(ctx, rec.LibraryID, oldest, upcoming)
}
