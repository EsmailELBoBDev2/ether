package catalog

import (
	"context"

	"github.com/braedonsaunders/ether/internal/core"
)

// StoredHistoryTitles resolves a history window from the mirror in batches.
// The history renderer applies the viewer's current policy and may fall back
// to a saved snapshot for an owner when the catalogue row has gone away.
func (c *Catalog) StoredHistoryTitles(ctx context.Context, keys []core.RatingKey) ([]core.Title, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	aliases, err := c.ResolveTitleAliases(ctx, keys)
	if err != nil {
		return nil, err
	}
	current := make([]core.RatingKey, 0, len(keys))
	seen := make(map[core.RatingKey]bool, len(keys))
	for _, key := range keys {
		if alias := aliases[key]; alias != 0 {
			key = alias
		}
		if !seen[key] {
			seen[key] = true
			current = append(current, key)
		}
	}
	stored, err := c.readStoredBatch(ctx, current)
	if err != nil {
		return nil, err
	}
	titles := make([]core.Title, 0, len(stored))
	for _, key := range current {
		if row, ok := stored[key]; ok {
			titles = append(titles, row.t)
		} else if title, ok := c.summaryTitle(key); ok {
			titles = append(titles, title)
		}
	}
	if err := c.ProjectEpisodeTitles(ctx, titles); err != nil {
		return nil, err
	}
	var needsOwned []core.RatingKey
	admitted := make(map[core.RatingKey]bool, len(titles))
	for i := range titles {
		t := &titles[i]
		if c.visibleTitle(t) || c.hasPinnedChild(ctx, t) {
			admitted[t.Key] = true
		} else if !t.Adult {
			needsOwned = append(needsOwned, t.Key)
		}
	}
	owned, err := c.ArrLibraryDownloadedMany(ctx, needsOwned)
	if err != nil {
		return nil, err
	}
	out := titles[:0]
	for _, title := range titles {
		if admitted[title.Key] || owned[title.Key] {
			out = append(out, title)
		}
	}
	return out, nil
}
