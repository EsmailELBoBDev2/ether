package pluginitems

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/libraryfilter"
	"github.com/braedonsaunders/ether/internal/store"
)

func init() {
	store.Register("pluginitems", 34, `CREATE INDEX IF NOT EXISTS plugin_item_members_by_member ON plugin_item_members(item_ref,member_ref,position);`)
	store.RegisterDialect("pluginitems", 34, store.Postgres, `SELECT 1;`)
}

// PostgreSQL builds the optional reverse lookup outside migrations and
// transactions. A missing or interrupted build uses the bounded position plan.
func (s *Service) runPlaylistIndexWorker() {
	defer close(s.playlistIndexDone)
	ctx := s.bgCtx
	for {
		valid, err := s.ensurePlaylistIndex(ctx)
		if valid {
			s.playlistReverseReady.Store(true)
			return
		}
		if err != nil && ctx.Err() == nil {
			s.log.Warn("plugin playlist index build deferred", "err", err)
		}
		timer := time.NewTimer(30 * time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func (s *Service) ensurePlaylistIndex(ctx context.Context) (bool, error) {
	const status = `SELECT COALESCE((SELECT indisvalid FROM pg_index
		WHERE indexrelid=to_regclass('plugin_item_members_by_member')),false)`
	var valid bool
	if err := s.db.QueryRowContext(ctx, status).Scan(&valid); err != nil || valid || !s.leader() {
		return valid, err
	}
	unlock, acquired, err := store.TrySessionLock(ctx, s.db, "plugin-items-playlist-reverse-index")
	if err != nil || !acquired {
		return false, err
	}
	defer unlock()
	if err := s.db.QueryRowContext(ctx, status).Scan(&valid); err != nil || valid {
		return valid, err
	}
	if _, err := s.db.ExecContext(ctx, `DROP INDEX CONCURRENTLY IF EXISTS plugin_item_members_by_member`); err != nil {
		return false, err
	}
	_, err = s.db.ExecContext(ctx, `CREATE INDEX CONCURRENTLY plugin_item_members_by_member ON plugin_item_members(item_ref,member_ref,position)`)
	return err == nil, err
}

const PlaylistPageScanBudget = 2048

type PlaylistGrant struct {
	CollectionID int64
	Policy       *libraryfilter.Filter
}

// GrantedPlaylistPage filters playlist edges through the same item and
// parent membership used for direct access. Sparse grants seek playlist
// edges by member ref. Dense grants seek the next range in playlist order.
func (s *Service) GrantedPlaylistPage(ctx context.Context, q BrowseQuery, playlist core.ItemRef, grants []PlaylistGrant, after, limit, scanBudget int) ([]core.KindItem, []int, int, error) {
	if len(grants) == 0 {
		return nil, nil, -1, nil
	}
	limit = min(max(limit, 1), MaxBrowseLimit)
	grantIDs := make([]any, 0, len(grants))
	for _, g := range grants {
		grantIDs = append(grantIDs, g.CollectionID)
	}
	// The last position is an index seek. The collection tallies contain
	// only one row per level, so choosing a driver never counts playlist edges.
	var last int
	if err := s.db.QueryRowContext(ctx, `SELECT COALESCE((SELECT position FROM plugin_item_members
		WHERE item_ref=? ORDER BY position DESC LIMIT 1),-1)`, playlist).Scan(&last); err != nil {
		return nil, nil, -1, err
	}
	if after >= last {
		return nil, nil, -1, nil
	}
	isPG := store.DialectOf(s.db) == store.Postgres
	dense := scanBudget > 0 || (isPG && !s.playlistReverseReady.Load())
	for _, g := range grants {
		if dense {
			break
		}
		tally, err := s.collectionBrowseTally(ctx, BrowseQuery{LibraryID: q.LibraryID, CollectionID: g.CollectionID, AnyLevel: true}, "", "")
		if err != nil {
			return nil, nil, -1, err
		}
		if tally.total > max(128, (last+1)/8) {
			dense = true
			break
		}
	}
	where, args, _, empty, err := s.buildBrowsePredicates(ctx, q, "", q.Level, "sort_title", "str", false, false, limit, browseTallyInfo{})
	if err != nil || empty {
		return nil, nil, -1, err
	}

	var policy strings.Builder
	var policyArgs []any
	for j, g := range grants {
		if j > 0 {
			policy.WriteString(" OR ")
		}
		policy.WriteString("(g.collection_id=?")
		policyArgs = append(policyArgs, g.CollectionID)
		if err := s.appendVisibilityForViewer(ctx, &policy, &policyArgs, q.LibraryID, g.Policy, false, q.ViewerID); err != nil {
			return nil, nil, -1, err
		}
		policy.WriteString(")")
	}

	columns := "i.item_ref,m.position"
	grantSet := store.Placeholders(len(grantIDs))
	var query string
	var queryArgs []any
	windowEnd := last
	if dense {
		if scanBudget <= 0 {
			scanBudget = PlaylistPageScanBudget
		}
		windowEnd = after + min(last-after, scanBudget)
		itemJoin := " CROSS JOIN plugin_items i INDEXED BY sqlite_autoindex_plugin_items_1 ON i.item_ref=m.member_ref"
		if isPG {
			itemJoin = " CROSS JOIN LATERAL (SELECT * FROM plugin_items WHERE item_ref=m.member_ref LIMIT 1) i"
		}
		query = `SELECT ` + columns + ` FROM plugin_item_members m` + itemJoin + `
			WHERE m.item_ref=? AND m.position>? AND m.position<=? AND ` + where + ` AND EXISTS (
				WITH RECURSIVE parents(ref,depth) AS (
					SELECT i.item_ref,0 UNION ALL
					SELECT p.parent_ref,a.depth+1 FROM parents a
					JOIN plugin_items p ON p.item_ref=a.ref
					WHERE p.parent_ref<>'' AND a.depth<5
				)
				SELECT 1 FROM parents p JOIN plugin_collection_items g ON g.item_ref=p.ref
				WHERE g.collection_id IN (` + grantSet + `) AND g.library_id=i.library_id AND g.live=1
				AND (` + policy.String() + `)
			) ORDER BY m.position LIMIT ?`
		queryArgs = append([]any{string(playlist), after, windowEnd}, args...)
		queryArgs = append(queryArgs, grantIDs...)
	} else {
		edgeJoin := " CROSS JOIN plugin_item_members m INDEXED BY plugin_item_members_by_member ON m.item_ref=? AND m.member_ref=g.item_ref AND m.position>?"
		itemJoin := " CROSS JOIN plugin_items i INDEXED BY sqlite_autoindex_plugin_items_1 ON i.item_ref=m.member_ref"
		childJoin := " CROSS JOIN plugin_items p INDEXED BY plugin_items_browse ON p.parent_ref=g.item_ref AND p.library_id=?"
		if isPG {
			edgeJoin = " CROSS JOIN LATERAL (SELECT position,member_ref FROM plugin_item_members WHERE item_ref=? AND member_ref=g.item_ref AND position>? ORDER BY position LIMIT " + strconv.Itoa(limit+1) + ") m"
			itemJoin = " CROSS JOIN LATERAL (SELECT * FROM plugin_items WHERE item_ref=m.member_ref LIMIT 1) i"
			childJoin = " CROSS JOIN LATERAL (SELECT item_ref FROM plugin_items WHERE parent_ref=g.item_ref AND library_id=? LIMIT " + strconv.Itoa(PlaylistPageScanBudget) + ") p"
		}
		query = `WITH RECURSIVE grants(collection_id,item_ref,depth) AS (
			SELECT collection_id,item_ref,0 FROM plugin_collection_items WHERE collection_id IN (` + grantSet + `) AND library_id=? AND live=1
			UNION
			SELECT g.collection_id,p.item_ref,g.depth+1 FROM grants g` + childJoin + ` WHERE g.depth<5
		), bounded_grants AS MATERIALIZED (SELECT * FROM grants LIMIT ` + strconv.Itoa(PlaylistPageScanBudget) + `), matched AS (
			SELECT DISTINCT ` + columns + ` FROM bounded_grants g` + edgeJoin + itemJoin + `
			WHERE ` + where + ` AND (` + policy.String() + `)
		) SELECT item_ref,position FROM matched ORDER BY position LIMIT ?`
		queryArgs = append(grantIDs, int64(q.LibraryID), int64(q.LibraryID), string(playlist), after)
		queryArgs = append(queryArgs, args...)
	}
	queryArgs = append(queryArgs, policyArgs...)
	queryArgs = append(queryArgs, limit+1)
	rows, err := s.db.QueryContext(ctx, query, queryArgs...)
	if err != nil {
		return nil, nil, -1, err
	}
	var refs []core.ItemRef
	var positions []int
	for rows.Next() {
		var ref core.ItemRef
		var pos int
		if err := rows.Scan(&ref, &pos); err != nil {
			rows.Close()
			return nil, nil, -1, err
		}
		refs = append(refs, ref)
		positions = append(positions, pos)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, nil, -1, err
	}
	next := -1
	if len(refs) > limit {
		refs, positions = refs[:limit], positions[:limit]
		next = positions[len(positions)-1]
	} else if windowEnd < last {
		next = windowEnd
	}
	byRef, err := s.fetchItemsByRefsWithArt(ctx, refs)
	if err != nil {
		return nil, nil, -1, err
	}
	items := make([]core.KindItem, 0, len(refs))
	keptPositions := positions[:0]
	for idx, ref := range refs {
		if item, ok := byRef[ref]; ok {
			items = append(items, item)
			keptPositions = append(keptPositions, positions[idx])
		}
	}
	return items, keptPositions, next, nil
}
