package catalog

import (
	"context"
	"slices"

	"github.com/braedonsaunders/ether/internal/core"
)

// PlexStaticMoviePlaylistPage reads ordered entries and the runtime aggregate
// of a static native movie playlist. Other sources can derive runtime or type
// from plugin data, so their existing renderer retains membership selection.
func (c *Catalog) PlexStaticMoviePlaylistPage(ctx context.Context, userID int64, key core.RatingKey, filter core.Filter, offset, limit int) (core.Page, bool, error) {
	filter.Type = core.TypeMovie
	filter = c.viewerPaging(ctx, filter)
	where, args, err := c.browseWhere(filter)
	if err != nil {
		return core.Page{}, true, err
	}
	const from = ` FROM state_playlist_items i
 JOIN state_playlists pl ON pl.id=i.playlist_id
 LEFT JOIN catalog_titles t ON t.key=i.rating_key
 WHERE i.playlist_id=? AND pl.user_id=? AND pl.smart_uri=''`
	const nativeMovie = `t.key IS NOT NULL AND i.rating_key>=1000000000000000 AND i.rating_key<2000000000000000 AND t.runtime_sec>0`
	var total, admitted int
	page := core.Page{TotalExact: true}
	summary := "SELECT COUNT(*),COUNT(CASE WHEN " + nativeMovie + " AND (" + where + ") THEN 1 END),COALESCE(SUM(t.runtime_sec),0)" + from
	if err := c.db.QueryRowContext(ctx, summary, append(args, key.TMDB(), userID)...).Scan(&total, &admitted, &page.PlaylistDurationSec); err != nil {
		return core.Page{}, true, err
	}
	if total != admitted {
		return core.Page{}, false, nil
	}
	page.Total = total
	if limit <= 0 || offset >= total {
		return page, true, nil
	}
	rows, err := c.db.QueryContext(ctx, `SELECT i.rating_key,i.item_id,i.position`+from+` ORDER BY i.position LIMIT ? OFFSET ?`, key.TMDB(), userID, limit, offset)
	if err != nil {
		return core.Page{}, true, err
	}
	var keys []core.RatingKey
	for rows.Next() {
		var k core.RatingKey
		var id, position int64
		if err := rows.Scan(&k, &id, &position); err != nil {
			rows.Close()
			return core.Page{}, true, err
		}
		keys = append(keys, k)
		page.PlaylistItemIDs = append(page.PlaylistItemIDs, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return core.Page{}, true, err
	}
	titles, err := c.CachedGetMany(ctx, slices.Clone(keys))
	if err != nil {
		return core.Page{}, true, err
	}
	for _, k := range keys {
		title, found := titles[k]
		if !found {
			return core.Page{}, false, nil
		}
		page.Items = append(page.Items, title)
	}
	return page, true, nil
}
