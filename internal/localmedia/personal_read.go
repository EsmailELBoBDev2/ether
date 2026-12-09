package localmedia

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

// PersonalBrowse describes one folder or subtree listing. After identifies an
// exclusive boundary in the same scope and ordering. Offset supports clients
// which send a numeric start index.
type PersonalBrowse struct {
	Scope                      string
	Folders, Videos, Recursive bool
	ByDate, Desc               bool
	Limit, Offset              int
	After                      core.RatingKey
	Watched                    *bool
	ViewerID                   int64
	Pending                    map[core.RatingKey]bool
}

func (s *Service) BrowsePersonal(ctx context.Context, libraryID core.LibraryID, q PersonalBrowse) (PersonalDirectoryPage, error) {
	var page PersonalDirectoryPage
	if s == nil || !libraryAllowed(ctx, libraryID) {
		return page, nil
	}
	limit, offset := normalizePersonalPageBounds(q.Limit, q.Offset)
	if q.Watched != nil && q.Limit == 5001 {
		limit = q.Limit // One additional row for the protocol lookahead.
	}
	var read store.Querier = s.db
	var rankTx *sql.Tx
	if q.Watched == nil && q.After == 0 && offset >= personalRankSpan {
		var err error
		rankTx, err = s.personalReadSnapshot(ctx)
		if err != nil {
			return page, err
		}
		defer func() { _ = rankTx.Rollback() }()
		read = rankTx
	}
	afterKind, afterID := 0, int64(0)
	if id, ok := q.After.LocalFileID(); ok {
		afterKind, afterID = 1, id
	} else if id, ok := q.After.LocalFolderID(); ok {
		afterID = id
	} else if q.After != 0 {
		return page, ErrNotFound
	}
	for kind, include := range []bool{q.Folders, q.Videos} {
		if !include {
			continue
		}
		total, err := personalCount(ctx, read, libraryID, q.Scope, kind, !q.Recursive)
		if err != nil {
			return page, err
		}
		page.Total += total
		if kind == 0 {
			page.FolderTotal = total
		} else {
			page.ItemTotal = total
		}
		if kind < afterKind || limit == 0 {
			continue
		}
		sortColumn := "title"
		if q.ByDate && kind == 1 {
			sortColumn = "mtime"
		}
		dir, op := " ASC", ">"
		if q.Desc && (!q.ByDate || kind == 1) {
			dir, op = " DESC", "<"
		}
		where := "e.library_id=? AND e.scope=? AND e.kind=?"
		args := []any{int64(libraryID), q.Scope, kind}
		if !q.Recursive {
			where += " AND e.direct=1"
		}
		if kind == afterKind && afterID > 0 {
			var value any
			err := read.QueryRowContext(ctx, `SELECT e.`+sortColumn+` FROM local_personal_entries e WHERE `+where+` AND e.entry_id=?`,
				append(args, afterID)...).Scan(&value)
			if errors.Is(err, sql.ErrNoRows) {
				return page, ErrNotFound
			}
			if err != nil {
				return page, err
			}
			where += " AND (e." + sortColumn + ",e.entry_id)" + op + "(?,?)"
			args = append(args, value, afterID)
		}
		base := core.LocalKey(0)
		if kind == 0 {
			base = core.LocalFolderKey(1) - 1
		}
		prefix, from := "", "local_personal_entries e"
		if q.Watched != nil {
			var on, off []any
			for key, watched := range q.Pending {
				id, ok := key.LocalFileID()
				if kind == 0 {
					id, ok = key.LocalFolderID()
				}
				if ok && watched {
					on = append(on, id)
				} else if ok {
					off = append(off, id)
				}
			}
			next := base + core.RatingKey(core.PluginKeyBase)
			if kind == 0 {
				next = base + core.RatingKey(core.LocalFolderMaxSeq)
			}
			watchSQL := `SELECT rating_key-? AS entry_id FROM state_watch
				WHERE user_id=? AND rating_key>? AND rating_key<? AND view_count>0`
			watchArgs := []any{int64(base), q.ViewerID, int64(base), int64(next)}
			if len(off) > 0 {
				watchSQL += " AND rating_key-? NOT IN (" + personalPlaceholders(len(off)) + ")"
				watchArgs = append(watchArgs, int64(base))
				watchArgs = append(watchArgs, off...)
			}
			for _, id := range on {
				watchSQL += " UNION SELECT CAST(? AS BIGINT)"
				watchArgs = append(watchArgs, id)
			}
			if *q.Watched {
				// The viewer's completed rows are the selective side. The
				// materialized CTE keeps unrelated watch history out of the join.
				prefix = "WITH watched AS MATERIALIZED (" + watchSQL + ") "
				from = "watched CROSS JOIN local_personal_entries e"
				where += " AND e.entry_id=watched.entry_id"
				args = append(watchArgs, args...)
			} else {
				where += ` AND NOT EXISTS(SELECT 1 FROM state_watch w
					WHERE w.user_id=? AND w.rating_key=e.entry_id+? AND w.view_count>0`
				args = append(args, q.ViewerID, int64(base))
				if len(off) > 0 {
					where += " AND e.entry_id NOT IN (" + personalPlaceholders(len(off)) + ")"
					args = append(args, off...)
				}
				where += ")"
				if len(on) > 0 {
					where += " AND e.entry_id NOT IN (" + personalPlaceholders(len(on)) + ")"
					args = append(args, on...)
				}
			}
		}
		startFilteredOffset := offset
		start := offset
		skipFiltered := q.Watched != nil && q.Folders && q.Videos && kind == 0
		if skipFiltered {
			// Filtered folders precede filtered videos. The caller can use
			// After for a continuation without walking earlier matching rows.
			start = 0
		}
		if q.Watched == nil && (q.After == 0 || kind != afterKind) && offset >= total {
			offset -= total
			continue
		}
		take := limit
		if skipFiltered {
			take += offset
		}
		// Limit the ordered index walk before fetching description and file rows.
		pick := "SELECT e.entry_id,e." + sortColumn + " AS sort_value FROM " + from + " WHERE " + where +
			" ORDER BY e." + sortColumn + dir + ",e.entry_id" + dir + " LIMIT ? OFFSET ?"
		args = append(args, take, start)
		if rankTx != nil && offset >= personalRankSpan {
			pick, args, err = personalRankPage(ctx, rankTx, libraryID, q, kind, offset, take)
			if err != nil {
				return page, err
			}
		}
		order := " ORDER BY page.sort_value" + dir + ",page.entry_id" + dir
		var n int
		if kind == 0 {
			folders, err := queryPersonalFolders(ctx, read, libraryID, prefix+`
				SELECT f.id,f.path,f.parent_path,f.name,COALESCE(pf.id,0),
				(SELECT COALESCE(SUM(total),0) FROM local_personal_counts c WHERE c.library_id=f.library_id AND c.scope=f.path AND c.direct=1)
				FROM (`+pick+`) page JOIN local_personal_folders f ON f.id=page.entry_id
				LEFT JOIN local_personal_folders pf ON pf.library_id=f.library_id AND pf.path=f.parent_path`+order, args...)
			if err != nil {
				return page, err
			}
			n = len(folders)
			page.Folders = folders
			if skipFiltered {
				page.Folders = folders[min(offset, n):]
			}
			limit -= len(page.Folders)
		} else {
			items, err := queryPersonalItems(ctx, read, prefix+`
				SELECT p.file_id,f.root_id,p.library_id,p.parent_path,f.relpath,p.folder_chain,p.title,f.size,p.mtime,f.probe,COALESCE(pf.id,0)
				FROM (`+pick+`) page JOIN local_personal p ON p.file_id=page.entry_id
				JOIN local_files f ON f.id=p.file_id
				LEFT JOIN local_personal_folders pf ON pf.library_id=p.library_id AND pf.path=p.parent_path`+order, args...)
			if err != nil {
				return page, err
			}
			n = len(items)
			page.Items = items
			limit -= len(page.Items)
		}
		offset = 0
		if skipFiltered {
			offset = max(0, startFilteredOffset-n)
		}
	}
	return page, nil
}

func personalPlaceholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

func queryPersonalFolders(ctx context.Context, read store.Querier, libraryID core.LibraryID, query string, args ...any) ([]PersonalFolder, error) {
	rows, err := read.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []PersonalFolder
	for rows.Next() {
		fd := PersonalFolder{LibraryID: libraryID}
		if err := rows.Scan(&fd.ID, &fd.Path, &fd.ParentPath, &fd.Name, &fd.ParentID, &fd.ChildCount); err != nil {
			return nil, err
		}
		out = append(out, fd)
	}
	return out, rows.Err()
}
