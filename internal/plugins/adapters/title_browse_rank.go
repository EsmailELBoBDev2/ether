package adapters

import (
	"context"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend"
)

// RootTitleBrowseRank shares the plugin browse policy and type-to-level
// mapping. Its rows carry only the key and values needed by the union sort.
func (c *KindCatalog) RootTitleBrowseRank(ctx context.Context, lib core.Library, q frontend.ItemQuery) (core.TitleBrowseRank, error) {
	rec, bq, matched, err := c.browseQuery(ctx, lib, q, "", q.Limit)
	if err != nil || !matched {
		return core.TitleBrowseRank{}, err
	}
	var durationFields []string
	if q.Sort == core.SortDuration {
		for _, f := range rec.Decl.Fields {
			if f.Type == "duration" {
				durationFields = append(durationFields, f.Key)
			}
		}
		durationFields = append(durationFields, "duration", "runtime", "length")
	}
	return c.items.TitleBrowseRank(ctx, bq, q.Sort, durationFields, q.Resumable)
}
