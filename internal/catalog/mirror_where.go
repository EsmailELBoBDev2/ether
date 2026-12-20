package catalog

import (
	"context"
	"slices"
	"sort"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

// SnapshotWhere is SnapshotAt for the browsable titles that also satisfy
// predicate, a SQL condition on catalog_titles aliased t whose placeholders
// take args. The titles carry the same facts as SnapshotAt's, in the same
// order (most popular first, then key), so an evaluator can read only the
// titles its rules could match.
//
// The matching keys are read in one statement and the titles are then read
// mirrorSnapshotChunk at a time, so the statements grow with the titles
// that match, not with the catalogue.
func (m *Mirror) SnapshotWhere(ctx context.Context, now time.Time, predicate string, args []any) ([]MirrorItem, error) {
	cond := ""
	if predicate != "" {
		cond = " AND (" + predicate + ")"
	}
	keys, err := m.snapshotCandidateKeys(ctx, SnapshotWhereKeys(predicate), args...)
	if err != nil {
		return nil, err
	}
	// Unordered, so the plan can start from whichever index the condition
	// is most selective on.
	slices.Sort(keys)
	var items []*MirrorItem
	byKey := make(map[core.RatingKey]*MirrorItem, len(keys))
	for start := 0; start < len(keys); start += mirrorSnapshotChunk {
		end := min(start+mirrorSnapshotChunk, len(keys))
		lo, hi := int64(keys[start])-1, int64(keys[end-1])
		part := append(append([]any{}, args...), lo, hi)
		if err := m.snapshotRows(ctx, cond+` AND t.key>? AND t.key<=?`, part, &items, byKey); err != nil {
			return nil, err
		}
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].Title.Popularity != items[j].Title.Popularity {
			return items[i].Title.Popularity > items[j].Title.Popularity
		}
		return items[i].Title.Key < items[j].Title.Key
	})
	titles := make([]core.Title, len(items))
	for i, item := range items {
		titles[i] = item.Title
	}
	if err := applyAirAddedTimes(ctx, m.db, titles, now); err != nil {
		return nil, err
	}
	out := make([]MirrorItem, len(items))
	for i, item := range items {
		item.Title.AddedAt = titles[i].AddedAt
		out[i] = *item
	}
	return out, nil
}

// SnapshotWhereKeys is the statement SnapshotWhere reads the matching keys
// with, for plan checks.
func SnapshotWhereKeys(predicate string) string {
	cond := ""
	if predicate != "" {
		cond = " AND (" + predicate + ")"
	}
	return `SELECT t.key FROM catalog_titles t WHERE ` + mirrorBrowsableWhere + cond
}
