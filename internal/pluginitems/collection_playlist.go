package pluginitems

import (
	"context"
	"strings"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/libraryfilter"
	"github.com/braedonsaunders/ether/internal/store"
)

func init() {
	store.Register("pluginitems", 34, `CREATE INDEX IF NOT EXISTS plugin_item_members_by_member ON plugin_item_members(item_ref,member_ref,position);`)
}

type PlaylistGrant struct {
	CollectionID int64
	Policy       *libraryfilter.Filter
}

// GrantedPlaylistPage filters playlist edges through the same item and
// parent membership used for direct access. Sparse grants seek playlist
// edges by member ref. Dense grants seek the next range in playlist order.
func (s *Service) GrantedPlaylistPage(ctx context.Context, q BrowseQuery, playlist core.ItemRef, grants []PlaylistGrant, after, limit int) ([]core.KindItem, []int, bool, error) {
	if len(grants) == 0 {
		return nil, nil, false, nil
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
		return nil, nil, false, err
	}
	if after >= last {
		return nil, nil, false, nil
	}
	var dense bool
	for _, g := range grants {
		tally, err := s.collectionBrowseTally(ctx, BrowseQuery{LibraryID: q.LibraryID, CollectionID: g.CollectionID, AnyLevel: true}, "", "")
		if err != nil {
			return nil, nil, false, err
		}
		if tally.total > max(128, (last+1)/8) {
			dense = true
			break
		}
	}
	isPG := store.DialectOf(s.db) == store.Postgres
	where, args, _, empty, err := s.buildBrowsePredicates(ctx, q, "", q.Level, "sort_title", "str", false, false, limit, browseTallyInfo{})
	if err != nil || empty {
		return nil, nil, false, err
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
			return nil, nil, false, err
		}
		policy.WriteString(")")
	}

	columns := "i.item_ref,m.position"
	grantSet := store.Placeholders(len(grantIDs))
	var query string
	var queryArgs []any
	if dense {
		query = `SELECT ` + columns + ` FROM plugin_item_members m
			CROSS JOIN plugin_items i ON i.item_ref=m.member_ref
			WHERE m.item_ref=? AND m.position>? AND ` + where + ` AND EXISTS (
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
		queryArgs = append([]any{string(playlist), after}, args...)
		queryArgs = append(queryArgs, grantIDs...)
	} else {
		edgeSource := "plugin_item_members m"
		itemSource := "plugin_items i"
		childSource := "plugin_items p"
		if !isPG {
			edgeSource += " INDEXED BY plugin_item_members_by_member"
			itemSource += " INDEXED BY sqlite_autoindex_plugin_items_1"
			childSource += " INDEXED BY plugin_items_browse"
		}
		query = `WITH RECURSIVE grants(collection_id,item_ref,depth) AS (
			SELECT collection_id,item_ref,0 FROM plugin_collection_items WHERE collection_id IN (` + grantSet + `) AND library_id=? AND live=1
			UNION
			SELECT g.collection_id,p.item_ref,g.depth+1 FROM grants g
			CROSS JOIN ` + childSource + ` ON p.parent_ref=g.item_ref AND p.library_id=? WHERE g.depth<5
		), matched AS (
			SELECT DISTINCT ` + columns + ` FROM grants g
			CROSS JOIN ` + edgeSource + ` ON m.item_ref=? AND m.member_ref=g.item_ref AND m.position>?
			CROSS JOIN ` + itemSource + ` ON i.item_ref=m.member_ref
			WHERE ` + where + ` AND (` + policy.String() + `)
		) SELECT item_ref,position FROM matched ORDER BY position LIMIT ?`
		queryArgs = append(grantIDs, int64(q.LibraryID), int64(q.LibraryID), string(playlist), after)
		queryArgs = append(queryArgs, args...)
	}
	queryArgs = append(queryArgs, policyArgs...)
	queryArgs = append(queryArgs, limit+1)
	rows, err := s.db.QueryContext(ctx, query, queryArgs...)
	if err != nil {
		return nil, nil, false, err
	}
	var refs []core.ItemRef
	var positions []int
	for rows.Next() {
		var ref core.ItemRef
		var pos int
		if err := rows.Scan(&ref, &pos); err != nil {
			rows.Close()
			return nil, nil, false, err
		}
		refs = append(refs, ref)
		positions = append(positions, pos)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, nil, false, err
	}
	more := len(refs) > limit
	if more {
		refs, positions = refs[:limit], positions[:limit]
	}
	byRef, err := s.fetchItemsByRefsWithArt(ctx, refs)
	if err != nil {
		return nil, nil, false, err
	}
	items := make([]core.KindItem, 0, len(refs))
	keptPositions := positions[:0]
	for idx, ref := range refs {
		if item, ok := byRef[ref]; ok {
			items = append(items, item)
			keptPositions = append(keptPositions, positions[idx])
		}
	}
	return items, keptPositions, more, nil
}
