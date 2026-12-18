package adapters

import (
	"context"
	"slices"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/pluginitems"
)

// HydrateShelfArtwork reads a single artwork batch for the selected titles
// and their displayed ancestors. Candidate projection already resolved the
// ancestry and card shape, so there is no need to project the page again.
func (c *KindCatalog) HydrateShelfArtwork(ctx context.Context, rows []frontend.Row) error {
	var keys []core.RatingKey
	for _, row := range rows {
		for _, title := range row.Items {
			keys = append(keys, title.Key, title.ParentKey)
			for _, parent := range title.MediaParents {
				keys = append(keys, parent.Key)
			}
		}
	}
	items, err := c.items.GetByKeys(ctx, keys)
	if err != nil {
		return err
	}
	for i := range rows {
		for j := range rows[i].Items {
			title := &rows[i].Items[j]
			item, ok := items[title.Key]
			if !ok {
				// Stored parts and synthetic playback keys inherit their
				// artwork from the projected parent.
				item, ok = items[title.ParentKey]
			}
			if ok {
				pluginitems.ApplyArtwork(title, item.Item)
			}
			title.MediaParents = slices.Clone(title.MediaParents)
			for k := range title.MediaParents {
				parent := &title.MediaParents[k]
				if (title.SelfChild || title.MediaRole == core.MediaRolePart) && k == 0 {
					continue
				}
				if item, ok := items[parent.Key]; ok {
					var projected core.Title
					pluginitems.ApplyArtwork(&projected, item.Item)
					parent.BackdropPath = projected.BackdropPath
				}
			}
		}
	}
	return nil
}
