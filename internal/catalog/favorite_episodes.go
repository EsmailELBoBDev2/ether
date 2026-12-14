package catalog

import (
	"context"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

// favoritesTitleJoinSQLite pins the join order with CROSS JOIN, which SQLite
// treats as "left table drives": with a covering favorites index the planner
// otherwise walks every released episode and probes the viewer's favorites,
// which scales with the library instead of the favorite set.
const favoritesTitleJoinSQLite = ` FROM favorites_items f CROSS JOIN catalog_titles e ON e.key=CAST(f.subject_id AS INTEGER) JOIN catalog_titles t ON t.key=e.show_key`

func (c *Catalog) favoritesJoin() string {
	if store.DialectOf(c.db) == store.Postgres {
		// Cast the decimal subject ID so the lookup can use the title key.
		return ` FROM favorites_items f` + postgresEpisodeKeyJoins("CAST(f.subject_id AS BIGINT)")
	}
	return favoritesTitleJoinSQLite
}

// favoriteEpisodesWhere is playedEpisodesWhere's filter shape without the
// watched predicate: the series and episode predicates a browse filter names.
func (c *Catalog) favoriteEpisodesWhere(ctx context.Context, show core.Filter, showKey core.RatingKey) (string, []any, error) {
	if err := c.ensureCatalogueSources(ctx, show); err != nil {
		return "", nil, err
	}
	show = c.viewerPaging(ctx, show)
	where, args, err := c.storedEpisodesWhere(show)
	if err != nil {
		return "", nil, err
	}
	if showKey != 0 {
		where += " AND t.key=?"
		args = append(args, showKey)
	}
	return where, args, nil
}

// FavoriteEpisodesByKey pages a viewer's favorite episodes in Jellyfin's
// episode SortName order — series sort title, then season, then episode — of
// the series and episodes the browse filter show admits, restricted to one
// series when showKey is nonzero. It joins the viewer's favorite rows to the
// catalogue, so the page and its total follow the favorite set, not the
// library; no series is ever expanded.
func (c *Catalog) FavoriteEpisodesByKey(ctx context.Context, show core.Filter, userID int64, showKey core.RatingKey, offset, limit int) ([]core.Title, error) {
	where, args, err := c.favoriteEpisodesWhere(ctx, show, showKey)
	if err != nil {
		return nil, err
	}
	q := `SELECT ` + prefixedCols("e") + c.favoritesJoin() +
		` WHERE f.viewer_id=? AND f.kind='title' AND ` + where +
		` ORDER BY t.sort_title ASC, e.season ASC, e.episode ASC, e.key ASC LIMIT ? OFFSET ?`
	a := append([]any{userID}, args...)
	a = append(a, limit, max(offset, 0))
	return c.queryPagedTitles(ctx, q, a...)
}

// CountFavoriteEpisodes counts FavoriteEpisodesByKey's whole set from the
// viewer's favorite rows.
func (c *Catalog) CountFavoriteEpisodes(ctx context.Context, show core.Filter, userID int64, showKey core.RatingKey) (int, error) {
	where, args, err := c.favoriteEpisodesWhere(ctx, show, showKey)
	if err != nil {
		return 0, err
	}
	var total int
	a := append([]any{userID}, args...)
	err = c.db.QueryRowContext(ctx, `SELECT COUNT(*)`+c.favoritesJoin()+
		` WHERE f.viewer_id=? AND f.kind='title' AND `+where, a...).Scan(&total)
	return total, err
}
