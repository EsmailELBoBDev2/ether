package catalog

import (
	"context"
	"sort"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

// An offset checkpoint counts matches of the complete SQL filter in title
// order. Use the same freshness stamps as the browse count and keep cursors
// separate per viewer even when their current policies share a count.
type titlePageScope struct {
	filter string
	viewer int64
	gen    uint64
	minute int64
}

type titlePageCursor struct {
	offset int
	title  string
	key    core.RatingKey
}

func (c *Catalog) titlePageFloor(scope titlePageScope, offset int) titlePageCursor {
	c.cacheMu.Lock()
	defer c.cacheMu.Unlock()
	cursors, _ := c.titlePageWalks.Get(scope)
	i := sort.Search(len(cursors), func(i int) bool { return cursors[i].offset > offset })
	if i == 0 {
		return titlePageCursor{}
	}
	return cursors[i-1]
}

func (c *Catalog) rememberTitlePage(scope titlePageScope, cursor titlePageCursor) {
	const maxCheckpoints = 64
	c.cacheMu.Lock()
	defer c.cacheMu.Unlock()
	cursors, _ := c.titlePageWalks.Get(scope)
	i := sort.Search(len(cursors), func(i int) bool { return cursors[i].offset >= cursor.offset })
	switch {
	case i < len(cursors) && cursors[i].offset == cursor.offset:
		cursors[i] = cursor
	case len(cursors) < maxCheckpoints:
		cursors = append(cursors, titlePageCursor{})
		copy(cursors[i+1:], cursors[i:])
		cursors[i] = cursor
	case i > 0:
		// Keep checkpoints for the deepest reads when the window is full.
		copy(cursors[:i-1], cursors[1:i])
		cursors[i-1] = cursor
	}
	c.titlePageWalks.Add(scope, cursors)
}

func (c *Catalog) smallTitlePageKeys(ctx context.Context, hint, where string, args []any, offset, limit int, scope titlePageScope, cacheable bool) ([]core.RatingKey, error) {
	var after titlePageCursor
	if cacheable && c.writeGen.Load() == scope.gen && c.minuteBucket() == scope.minute {
		after = c.titlePageFloor(scope, offset)
	}
	keys, last, err := c.readSmallTitlePage(ctx, hint, where, args, offset, limit, after)
	if err != nil || !cacheable {
		return keys, err
	}
	if c.writeGen.Load() != scope.gen || c.minuteBucket() != scope.minute {
		if after.offset != 0 {
			// The ordinal of the cached title may have moved during the read.
			keys, _, err = c.readSmallTitlePage(ctx, hint, where, args, offset, limit, titlePageCursor{})
		}
		return keys, err
	}
	if len(keys) != 0 {
		c.rememberTitlePage(scope, last)
	}
	return keys, nil
}

func (c *Catalog) readSmallTitlePage(ctx context.Context, hint, where string, args []any, offset, limit int, after titlePageCursor) ([]core.RatingKey, titlePageCursor, error) {
	// The caller verifies the top-level browsable equality so the index's
	// type, browsable and adult prefix leaves one title-ordered range.
	query := `SELECT t.key,t.sort_title FROM catalog_titles t` + hint + ` WHERE ` + where
	binding := append([]any{}, args...)
	if after.offset != 0 {
		query += ` AND (t.sort_title,t.key)>(?,?)`
		binding = append(binding, after.title, after.key)
	}
	query += ` ORDER BY t.sort_title ASC, t.key ASC LIMIT ? OFFSET ?`
	rows, err := store.QueryRead(ctx, c.metadataReader(ctx), query, append(binding, limit, offset-after.offset)...)
	if err != nil {
		return nil, titlePageCursor{}, err
	}
	defer rows.Close()
	keys := make([]core.RatingKey, 0, limit)
	var last titlePageCursor
	for rows.Next() {
		if err := rows.Scan(&last.key, &last.title); err != nil {
			return nil, titlePageCursor{}, err
		}
		keys = append(keys, last.key)
	}
	last.offset = offset + len(keys)
	return keys, last, rows.Err()
}
