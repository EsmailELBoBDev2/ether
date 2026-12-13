package watchlist

import (
	"context"
	"database/sql"
	"encoding/json"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

func init() {
	store.RegisterAfter("watchlist_source_snapshot", "watchlist")
	store.Register("watchlist_source_snapshot", 1, `CREATE INDEX IF NOT EXISTS watchlist_items_source ON watchlist_items(source,user_id,item_key);`)
}

type sourceScope struct {
	source     string
	viewer     int64
	allViewers bool
}

type sourceMembership struct {
	viewer int64
	key    core.RatingKey
}

type sourceDiff struct {
	keys           map[core.RatingKey]bool
	newTitles      []core.Title
	added, removed int
}

// reconcileSource replaces a source within its scope. Feed order is represented
// by descending addition times for new rows. Existing rows retain their history.
func (s *Service) reconcileSource(ctx context.Context, tx *sql.Tx, scope sourceScope, titles []core.Title, allowed func(*core.Title) bool, feedOrder bool) (sourceDiff, error) {
	query := `SELECT user_id,item_key FROM watchlist_items WHERE source=?`
	args := []any{scope.source}
	if !scope.allViewers {
		query += ` AND user_id=?`
		args = append(args, scope.viewer)
	}
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return sourceDiff{}, err
	}
	existing := make(map[sourceMembership]bool)
	for rows.Next() {
		var member sourceMembership
		if err := rows.Scan(&member.viewer, &member.key); err != nil {
			rows.Close()
			return sourceDiff{}, err
		}
		existing[member] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return sourceDiff{}, err
	}

	diff := sourceDiff{keys: make(map[core.RatingKey]bool, len(titles))}
	now := s.o.Now().Unix()
	for _, title := range titles {
		if !allowed(&title) || (feedOrder && diff.keys[title.Key]) {
			continue
		}
		member := sourceMembership{scope.viewer, title.Key}
		if !diff.keys[title.Key] && !existing[member] {
			diff.added++
		}
		delete(existing, member)
		addedAt := now
		if feedOrder {
			addedAt -= int64(len(diff.keys))
		}
		diff.keys[title.Key] = true
		raw, err := json.Marshal(title)
		if err != nil {
			return sourceDiff{}, err
		}
		added, err := storeAddAt(ctx, tx, scope.viewer, scope.source, title.Key, string(raw), addedAt)
		if err != nil {
			return sourceDiff{}, err
		}
		if added {
			diff.newTitles = append(diff.newTitles, title)
		}
	}

	for member := range existing {
		if _, err := tx.ExecContext(ctx, `DELETE FROM watchlist_items WHERE user_id=? AND source=? AND item_key=?`, member.viewer, scope.source, member.key); err != nil {
			return sourceDiff{}, err
		}
		if err := forgetItemChecks(ctx, tx, member.viewer, member.key); err != nil {
			return sourceDiff{}, err
		}
		diff.removed++
	}
	return diff, nil
}
