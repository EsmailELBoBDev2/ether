package pluginitems

import (
	"context"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

func init() {
	store.Register("pluginitems", 72, `
CREATE INDEX plugin_items_added_ascending ON plugin_items(library_id, added_at, item_ref);
CREATE INDEX plugin_items_title_ascending ON plugin_items(library_id, sort_title, item_ref);
CREATE INDEX plugin_items_title_descending ON plugin_items(library_id, sort_title DESC, item_ref);
CREATE INDEX plugin_items_level_added_asc ON plugin_items(library_id, level, added_at, item_ref);
CREATE INDEX plugin_items_level_added_desc ON plugin_items(library_id, level, added_at DESC, item_ref);
CREATE INDEX plugin_items_level_released_asc ON plugin_items(library_id, level, released, item_ref);
CREATE INDEX plugin_items_level_released_desc ON plugin_items(library_id, level, released DESC, item_ref);
CREATE INDEX plugin_items_level_title_desc ON plugin_items(library_id, level, sort_title DESC, item_ref);
`)
}

// The protocol order keeps refs ascending in both directions. For descending
// sorts use two index ranges so even a tie spanning the library can seek
// directly to its next ref.
func libraryBrowseRanges(plan browseQueryPlan, col, kind string, cursor browseCursor, desc bool) []releaseBrowseRange {
	where, args := plan.baseWhere, plan.baseArgs
	if cursor.ItemRef == "" {
		return []releaseBrowseRange{{where, args}}
	}
	var value any = cursor.IntVal
	if kind == "str" {
		value = cursor.StrVal
	}
	column := "i." + col
	if !desc {
		return []releaseBrowseRange{{
			where + " AND (" + column + ", i.item_ref) > (?, ?)",
			append(append([]any(nil), args...), value, cursor.ItemRef),
		}}
	}
	return []releaseBrowseRange{
		{where + " AND " + column + " = ? AND i.item_ref > ?", append(append([]any(nil), args...), value, cursor.ItemRef)},
		{where + " AND " + column + " < ?", append(append([]any(nil), args...), value)},
	}
}

func (s *Service) browseRanges(ctx context.Context, plan browseQueryPlan, spans []releaseBrowseRange, order string, limit int) ([]core.KindItem, error) {
	isPG := store.DialectOf(s.db) == store.Postgres
	var items []core.KindItem
	for _, span := range spans {
		query, args := plan.pageSQLAndArgs(isPG, prefixedItemCols("i."), span.where, span.args, order, limit-len(items))
		page, err := s.queryItems(ctx, query, args, false)
		if err != nil {
			return nil, err
		}
		items = append(items, page...)
		if len(items) == limit {
			break
		}
	}
	return items, nil
}

func libraryBrowseIndex(col string, desc, singleLevel bool) string {
	if singleLevel {
		switch col {
		case "added_at":
			if desc {
				return "plugin_items_level_added_desc"
			}
			return "plugin_items_level_added_asc"
		case "released":
			if desc {
				return "plugin_items_level_released_desc"
			}
			return "plugin_items_level_released_asc"
		case "sort_title":
			if desc {
				return "plugin_items_level_title_desc"
			}
			return "plugin_items_level_sort"
		}
	}
	switch col {
	case "added_at":
		if desc {
			return "plugin_items_added"
		}
		return "plugin_items_added_ascending"
	case "released":
		if desc {
			return "plugin_items_released"
		}
		return "plugin_items_released_ascending"
	case "sort_title":
		if desc {
			return "plugin_items_title_descending"
		}
		return "plugin_items_title_ascending"
	}
	return ""
}
