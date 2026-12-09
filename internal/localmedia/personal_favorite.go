package localmedia

import (
	"strconv"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

// Favorites use the favorite table's primary key in either direction. A
// positive filter starts from the viewer's personal rating-key range, and
// a negative filter checks the viewer/item key on each ordered candidate.
func personalFavoriteListing(dialect store.Dialect, q PersonalBrowse, kind int, where string, args []any) (string, string, string, []any) {
	base, end := rankVideoBase, rankVideoBase+core.PluginKeyBase
	if kind == 0 {
		base, end = rankFolderBase, rankFolderBase+core.LocalFolderMaxSeq
	}
	if !*q.Favorite {
		where += ` AND NOT EXISTS(SELECT 1 FROM favorites_items f WHERE f.viewer_id=? AND f.kind='title'
			AND f.subject_id=CAST(e.entry_id+? AS TEXT) LIMIT 1 OFFSET 0)`
		return "", "local_personal_entries e", where, append(args, q.ViewerID, base)
	}
	id := "CAST(f.subject_id AS BIGINT)"
	if dialect == store.Postgres {
		id = "CASE WHEN f.subject_id ~ '^[0-9]{16}$' THEN " + id + " END"
	}
	prefix := "WITH liked AS MATERIALIZED (SELECT (" + id + `)-? AS entry_id FROM favorites_items f
		WHERE f.viewer_id=? AND f.kind='title' AND f.subject_id>? AND f.subject_id<?
		AND length(f.subject_id)=16) `
	prefixArgs := []any{base, q.ViewerID, strconv.FormatInt(base, 10), strconv.FormatInt(end, 10)}
	where += " AND e.entry_id=liked.entry_id"
	return prefix, "liked CROSS JOIN local_personal_entries e", where, append(prefixArgs, args...)
}
