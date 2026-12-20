package experience

import (
	"context"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend"
)

// PostPlay constructs a recommendation row in the supplied rank order. The
// candidates' visibility is read as one batch, not once per pick, so a row
// with more shows does not read more series evidence.
func PostPlay(ctx context.Context, picks []core.PostPlayPick, viewer *core.User, visibility Visibility, seen map[core.RatingKey]bool, limit int) PostPlayRow {
	candidates := make([]core.Title, 0, len(picks))
	for _, pick := range picks {
		if !seen[pick.Title.Key] {
			candidates = append(candidates, pick.Title)
		}
	}
	visible := visibility.VisibleTitleMask(ctx, viewer, candidates)
	items := make([]core.Title, 0, len(candidates))
	for i, title := range candidates {
		if !visible[i] || seen[title.Key] {
			continue
		}
		seen[title.Key] = true
		items = append(items, title)
		if limit > 0 && len(items) >= limit {
			break
		}
	}
	return PostPlayRow{Purpose: core.RowPurpose("recommendation"), Items: items}
}

// UniqueRelated excludes previously served titles, recording all newly seen
// keys in row order so later rows cannot repeat them.
func UniqueRelated(ctx context.Context, viewer *core.User, visibility Visibility, items []core.Title, seen map[core.RatingKey]bool, limit int) []core.Title {
	ctx = visibility.PrepareTitles(core.WithCatalogViewer(ctx, viewer), viewer, items)
	out := items[:0:0]
	for _, item := range items {
		if !seen[item.Key] && visibility.Visible(ctx, viewer, &item) {
			seen[item.Key] = true
			out = append(out, item)
			if limit > 0 && len(out) >= limit {
				break
			}
		}
	}
	return out
}

type PostPlayRow = frontend.PostPlayRow
