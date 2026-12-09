package localmedia

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"

	"github.com/braedonsaunders/ether/internal/core"
)

// PersonalSecondarySort maps the comparator used by the mixed and filtered
// personal views. Unrated and undated personal entries tie by rating key.
func PersonalSecondarySort(sort core.SortOrder, desc bool) int {
	switch sort {
	case core.SortReleased, core.SortYear, core.SortRating, core.SortPopularity, core.SortAdded:
		return personalOrderKey
	case core.SortTitle:
		if desc {
			return personalOrderNameDesc
		}
		return personalOrderName
	case core.SortDuration:
		if desc {
			return personalOrderRuntimeDesc
		}
		return personalOrderRuntime
	case core.SortIndex:
		if desc {
			return personalOrderIndexDesc
		}
		return personalOrderIndex
	default:
		return 0
	}
}

type secondaryGroup struct {
	scope personalWatchScope
	kind  int
}

type secondaryNode struct {
	prefix string
	groups []personalWatchBucket
}

func (n secondaryNode) total() (total int) {
	for _, g := range n.groups {
		total += g.size
	}
	return
}

func (n secondaryNode) branch() bool {
	for _, g := range n.groups {
		if g.split {
			return true
		}
	}
	return false
}

type secondaryRow struct {
	key   string
	id    int64
	group int
}

func secondaryGroupRows(ctx context.Context, g secondaryGroup, idx int, prefix string) ([]secondaryRow, error) {
	pick, args := g.scope.pick(prefix, 0, personalRankSpan)
	rows, err := g.scope.tx.QueryContext(ctx, pick, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var result []secondaryRow
	for rows.Next() {
		r := secondaryRow{group: idx}
		if err := rows.Scan(&r.id, &r.key); err != nil {
			return nil, err
		}
		result = append(result, r)
	}
	return result, rows.Err()
}

func secondaryChildren(ctx context.Context, groups []secondaryGroup, n secondaryNode) ([]secondaryNode, error) {
	children := map[string][]personalWatchBucket{}
	for i, g := range groups {
		parent := n.groups[i]
		if parent.size == 0 {
			continue
		}
		var buckets []personalWatchBucket
		if parent.split {
			var err error
			buckets, err = g.scope.buckets(ctx, n.prefix)
			if err != nil {
				return nil, err
			}
		} else {
			// This kind stopped splitting earlier than the other. It
			// contributes at most one leaf of keys to this level.
			items, err := secondaryGroupRows(ctx, g, i, n.prefix)
			if err != nil {
				return nil, err
			}
			for _, r := range items {
				key := r.key[:min(len(r.key), len(n.prefix)+1)]
				if len(buckets) > 0 && buckets[len(buckets)-1].prefix == key {
					buckets[len(buckets)-1].size++
				} else {
					buckets = append(buckets, personalWatchBucket{prefix: key, size: 1})
				}
			}
		}
		for _, b := range buckets {
			parts := children[b.prefix]
			if parts == nil {
				parts = make([]personalWatchBucket, len(groups))
			}
			parts[i] = b
			children[b.prefix] = parts
		}
	}
	keys := make([]string, 0, len(children))
	for key := range children {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	out := make([]secondaryNode, 0, len(keys))
	for _, key := range keys {
		out = append(out, secondaryNode{prefix: key, groups: children[key]})
	}
	return out, nil
}

func secondaryLeaf(ctx context.Context, groups []secondaryGroup, n secondaryNode) ([]secondaryRow, error) {
	var out []secondaryRow
	for i, g := range groups {
		if n.groups[i].size == 0 {
			continue
		}
		rows, err := secondaryGroupRows(ctx, g, i, n.prefix)
		if err != nil {
			return nil, err
		}
		out = append(out, rows...)
	}
	slices.SortFunc(out, func(a, b secondaryRow) int { return strings.Compare(a.key, b.key) })
	return out, nil
}

func seekSecondary(ctx context.Context, groups []secondaryGroup, n secondaryNode, offset int) (secondaryNode, int, error) {
	for n.branch() {
		children, err := secondaryChildren(ctx, groups, n)
		if err != nil {
			return n, 0, err
		}
		found := false
		for _, child := range children {
			total := child.total()
			if offset < total {
				n, found = child, true
				break
			}
			offset -= total
		}
		if !found {
			return n, 0, sql.ErrNoRows
		}
	}
	return n, offset, nil
}

func secondaryAnchor(ctx context.Context, groups []secondaryGroup, n secondaryNode, key core.RatingKey) (int, bool, error) {
	var sortKey string
	for _, g := range groups {
		id, ok := key.LocalFileID()
		if g.kind == 0 {
			id, ok = key.LocalFolderID()
		}
		if !ok {
			continue
		}
		err := g.scope.tx.QueryRowContext(ctx, "SELECT sort_key FROM local_personal_rank_rows WHERE "+personalRankWhere+
			" AND entry_id=?", append(g.scope.group, id)...).Scan(&sortKey)
		if errors.Is(err, sql.ErrNoRows) {
			return 0, false, ErrNotFound
		}
		if err != nil {
			return 0, false, err
		}
		break
	}
	if sortKey == "" {
		return 0, false, ErrNotFound
	}
	var rank int
	for n.branch() {
		children, err := secondaryChildren(ctx, groups, n)
		if err != nil {
			return 0, false, err
		}
		found := false
		for _, child := range children {
			if strings.HasPrefix(sortKey, child.prefix) {
				n, found = child, true
				break
			}
			if child.prefix > sortKey {
				return rank, false, nil
			}
			rank += child.total()
		}
		if !found {
			return rank, false, nil
		}
	}
	rows, err := secondaryLeaf(ctx, groups, n)
	if err != nil {
		return 0, false, err
	}
	for _, r := range rows {
		if r.key >= sortKey {
			return rank, r.key == sortKey, nil
		}
		rank++
	}
	return rank, false, nil
}

func (s *Service) browseSecondary(ctx context.Context, library core.LibraryID, q PersonalBrowse, limit, offset int) (PersonalDirectoryPage, error) {
	var page PersonalDirectoryPage
	tx, err := s.personalReadSnapshot(ctx)
	if err != nil {
		return page, err
	}
	defer func() { _ = tx.Rollback() }()
	var groups []secondaryGroup
	var root secondaryNode
	for kind, include := range []bool{q.Folders, q.Videos} {
		if !include {
			continue
		}
		scope, err := newPersonalWatchScope(ctx, tx, library, q, kind)
		if err != nil {
			return page, err
		}
		nodes, err := scope.buckets(ctx, "~")
		if err != nil {
			return page, err
		}
		if len(nodes) > 0 && nodes[0].size > 0 {
			groups = append(groups, secondaryGroup{scope: scope, kind: kind})
			root.groups = append(root.groups, nodes[0])
		}
	}
	total := root.total()
	page.Total = total
	anchor := q.After
	if q.StartAt != 0 {
		anchor = q.StartAt
	}
	if q.AdjacentTo != 0 {
		anchor = q.AdjacentTo
	}
	if anchor != 0 {
		at, present, err := secondaryAnchor(ctx, groups, root, anchor)
		if err != nil {
			return page, err
		}
		switch {
		case q.AdjacentTo != 0:
			if !present {
				return page, ErrNotFound
			}
			start := max(0, at-1)
			page.Total = min(at+2, total) - start
			limit = min(limit, max(0, page.Total-offset))
			offset += start
		case q.StartAt != 0:
			if !present {
				return page, ErrNotFound
			}
			page.Total = total - at
			offset += at
		default:
			offset += at
			if present {
				offset++
			}
		}
	}
	keys := make([][]any, len(groups))
	for limit > 0 && offset < total {
		node, within, err := seekSecondary(ctx, groups, root, offset)
		if err != nil {
			return page, err
		}
		rows, err := secondaryLeaf(ctx, groups, node)
		if err != nil {
			return page, err
		}
		if within >= len(rows) {
			return page, errors.New("secondary personal ranks disagree with stored membership")
		}
		batch := rows[within:min(len(rows), within+limit)]
		for _, r := range batch {
			keys[r.group] = append(keys[r.group], r.key)
			key := core.LocalKey(r.id)
			if groups[r.group].kind == 0 {
				key = core.LocalFolderKey(r.id)
			}
			page.Order = append(page.Order, key)
		}
		limit, offset = limit-len(batch), offset+len(batch)
	}
	for i, group := range groups {
		if len(keys[i]) == 0 {
			continue
		}
		pick := "SELECT entry_id,sort_key AS sort_value FROM local_personal_rank_rows WHERE " + personalRankWhere +
			" AND sort_key IN (" + personalPlaceholders(len(keys[i])) + ")"
		if _, err := appendPersonalRows(ctx, tx, library, &page, group.kind, pick, " ASC", append(group.scope.group, keys[i]...)); err != nil {
			return page, err
		}
	}
	return page, nil
}
