package pluginitems

import (
	"context"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

// artistWatchAncestors starts with the viewer's completed plays, then resolves
// only those items and their ancestors. An unplayed library contributes no rows.
func artistWatchAncestors(libraryID core.LibraryID, viewerID int64) (string, []any) {
	return `WITH RECURSIVE watched_ancestors(ref, parent_ref, played_ref, plays, depth) AS (
		SELECT i.item_ref, i.parent_ref, i.item_ref, w.view_count, 0
		FROM state_watch w
		JOIN plugin_items i ON i.seq = w.rating_key - CAST(? AS BIGINT)
		WHERE w.user_id = ? AND w.view_count > 0 AND i.library_id = ?
		UNION ALL
		SELECT p.item_ref, p.parent_ref, w.played_ref, w.plays, w.depth + 1
		FROM watched_ancestors w
		JOIN plugin_items p ON p.item_ref = w.parent_ref
		WHERE p.library_id = ? AND w.depth < 16
	)`, []any{core.PluginKeyOffset, viewerID, libraryID, libraryID}
}

// BrowseMusicArtists orders stored artist rows before projecting a page.
func (s *Service) BrowseMusicArtists(ctx context.Context, q BrowseQuery, search string, sortBy core.SortOrder, desc bool, albumLevel string, offset int) (BrowsePage, error) {
	limit := min(max(q.Limit, 1), MaxBrowseLimit)
	tally, err := s.browseTallyProbe(ctx, q, "", q.Level)
	if err != nil {
		return BrowsePage{}, err
	}
	plan, err := s.buildBrowsePlan(ctx, q, "", q.Level, "sort_title", "str", desc, false, limit, tally)
	if err != nil || plan.empty {
		return BrowsePage{}, err
	}
	where, args := plan.fullWhereAndArgs()
	if tokens := tokenizeSearchQuery(search); len(tokens) > 0 {
		tally.totalExact = false
		if store.DialectOf(s.db) == store.Postgres {
			where += " AND i.search_tsv @@ to_tsquery('simple', ?)"
			args = append(args, buildPostgresTSQuery(tokens))
		} else {
			where += " AND i.seq IN (SELECT rowid FROM plugin_item_fts WHERE plugin_item_fts MATCH ?)"
			args = append(args, buildSQLiteFTSMatch(tokens))
		}
	}
	direction := "ASC"
	if desc {
		direction = "DESC"
	}
	var prefix, metric string
	var prefixArgs, metricArgs []any
	switch sortBy {
	case core.SortPlayCount:
		prefix, prefixArgs = artistWatchAncestors(q.LibraryID, q.ViewerID)
		prefix += `, artist_plays AS (
			SELECT ref, SUM(plays) AS plays
			FROM (SELECT DISTINCT ref, played_ref, plays FROM watched_ancestors) played
			GROUP BY ref
		) `
		metric = `COALESCE((SELECT plays FROM artist_plays p WHERE p.ref = i.item_ref), 0)`
	case core.SortAlbumCount:
		metric = `COALESCE((SELECT child_count FROM plugin_item_parent_tally t
			WHERE t.library_id = i.library_id AND t.parent_ref = i.item_ref AND t.child_level = ?), 0)`
		metricArgs = []any{albumLevel}
	}
	order := "i.sort_title " + direction + ", i.item_ref ASC"
	if metric != "" {
		order = metric + " " + direction + ", i.sort_title ASC, i.item_ref ASC"
	}
	pageArgs := append(append(append(append([]any(nil), prefixArgs...), args...), metricArgs...), limit, offset)
	items, err := s.queryItems(ctx, prefix+" SELECT "+prefixedItemCols("i.")+
		" FROM plugin_items i WHERE "+where+" ORDER BY "+order+" LIMIT ? OFFSET ?", pageArgs, true)
	if err != nil {
		return BrowsePage{}, err
	}
	total := tally.total
	if !tally.totalExact {
		err = s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM plugin_items i WHERE "+where, args...).Scan(&total)
		if err != nil {
			return BrowsePage{}, err
		}
	}
	return BrowsePage{Items: items, Total: total, TotalExact: true}, nil
}
