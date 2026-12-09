package pluginitems

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"strings"

	"github.com/braedonsaunders/ether/internal/contentrating"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/state"
)

type collectionRankFilter struct {
	viewer           int64
	cap, floor       int
	hasCap, hasFloor bool
	watched          *bool
}

func rankedCollectionFilter(ctx context.Context, q BrowseQuery) (collectionRankFilter, bool) {
	var f collectionRankFilter
	if q.ParentRef != "" || q.Hidden || q.PersonID > 0 || len(q.ExcludeKeys) > 0 || q.ReleaseFrom != nil ||
		hasActiveFacets(q.Facets) || hasActiveFacets(q.AllFacets) || hasActiveFacets(q.ExcludeFacets) ||
		hasActiveAnyGroups(q.AnyGroups) || len(q.Empty) > 0 || hasActiveExcludeQuery(q.ExcludeQuery) {
		return f, false
	}
	a, aok := q.Policy.PluginOnlyScoreFloor()
	b, bok := q.ScopePolicy.PluginOnlyScoreFloor()
	c, cok := q.TabPolicy.PluginOnlyScoreFloor()
	floor := max(a, b, c)
	if !aok || !bok || !cok || math.Trunc(floor) != floor {
		return f, false
	}
	f.floor, f.hasFloor = int(floor), floor > 0
	f.cap, f.hasCap = int(contentrating.EnforceLevelOf(q.MaxContentRating)), q.MaxContentRating != ""
	f.watched, f.viewer = q.Watched, q.ViewerID
	if f.viewer <= 0 {
		f.viewer = core.CatalogViewerID(ctx)
	}
	return f, true
}

func (f collectionRankFilter) restricted() bool {
	return f.hasCap || f.hasFloor || f.watched != nil
}

func (f collectionRankFilter) ratingSQL(alias string) (string, []any) {
	var where string
	var args []any
	if f.hasCap {
		where += " AND " + alias + "rating_level>0 AND " + alias + "rating_level<=?"
		args = append(args, f.cap)
	}
	if f.hasFloor {
		where += " AND " + alias + "score_band>=?"
		args = append(args, f.floor)
	}
	return where, args
}

func (f collectionRankFilter) rowSQL() (string, []any) {
	where, args := f.ratingSQL("")
	if f.watched == nil {
		return where, args
	}
	if f.viewer <= 0 {
		if *f.watched {
			where += " AND 0=1"
		}
		return where, args
	}
	exists := "EXISTS"
	if !*f.watched {
		exists = "NOT EXISTS"
	}
	return where + " AND " + exists + "(SELECT 1 FROM (" + state.CompletedWatchRowsSQL + ") w WHERE w.user_id=? AND w.rating_key=plugin_collection_rank_rows.rating_key LIMIT 1 OFFSET 0)", append(args, f.viewer)
}

type collectionRankBucketSizeRow struct {
	prefix      string
	size, split int
}

func (f collectionRankFilter) buckets(ctx context.Context, tx *sql.Tx, group []any, parent, dir string) ([]collectionRankBucketSizeRow, error) {
	cols := "b.prefix,b.total,b.split"
	where := "b.collection_id=? AND b.library_id=? AND b.scope=? AND b.ordering=? AND b.parent=?"
	var args []any
	if f.restricted() {
		condition, ratingArgs := f.ratingSQL("a.")
		var user string
		switch {
		case f.watched == nil || f.viewer <= 0 && !*f.watched:
			user = "AND a.user_id=0"
		case f.viewer <= 0:
			user = "AND 0=1"
		case *f.watched:
			user = "AND a.user_id=?"
			args = append(args, f.viewer)
		default:
			user = "AND a.user_id IN (0,?)"
			args = append(args, f.viewer)
		}
		size := "a.total"
		if f.watched != nil && !*f.watched && f.viewer > 0 {
			size = "CASE WHEN a.user_id=0 THEN a.total ELSE -a.total END"
		}
		cols = "b.prefix,COALESCE((SELECT SUM(" + size + ") FROM " + collectionAdmission +
			" a WHERE " + collectionRankMatch("a", "b") + " AND a.prefix=b.prefix " + user + condition + " LIMIT 1 OFFSET 0),0),b.split"
		args = append(args, ratingArgs...)
	}
	args = append(args, group...)
	args = append(args, parent)
	rows, err := tx.QueryContext(ctx, "SELECT "+cols+" FROM plugin_collection_rank_buckets b WHERE "+where+" ORDER BY b.prefix "+dir, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []collectionRankBucketSizeRow
	for rows.Next() {
		var b collectionRankBucketSizeRow
		if err := rows.Scan(&b.prefix, &b.size, &b.split); err != nil {
			return nil, err
		}
		result = append(result, b)
	}
	return result, rows.Err()
}

func (f collectionRankFilter) count(ctx context.Context, tx *sql.Tx, group []any) (int, error) {
	if !f.restricted() {
		return collectionRankTotal(ctx, tx, group)
	}
	root, err := f.buckets(ctx, tx, group, "~", "ASC")
	if err != nil || len(root) == 0 {
		return 0, err
	}
	return root[0].size, nil
}

func (f collectionRankFilter) position(ctx context.Context, tx *sql.Tx, group []any, desc bool, cur browseCursor, kind string) (int, bool, error) {
	if cur.ItemRef == "" {
		return 0, true, nil
	}
	var key string
	var value browseSortValue
	err := tx.QueryRowContext(ctx, `SELECT sort_key,v_text,v_int,v_real FROM plugin_collection_rank_rows WHERE `+collectionRankGroupWhere+` AND item_ref=?`,
		append(append([]any(nil), group...), cur.ItemRef)...).Scan(&key, &value.Str, &value.Int, &value.Float)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	if cur.Phase == 1 || kind == "str" {
		if cur.StrVal != value.Str {
			return 0, false, nil
		}
	} else if kind == "int" || kind == "field" {
		if cur.IntVal != value.Int || kind == "field" && cur.FloatVal != value.Float {
			return 0, false, nil
		}
	} else if cur.FloatVal != value.Float {
		return 0, false, nil
	}
	dir, op := "ASC", "<="
	if desc {
		dir, op = "DESC", ">="
	}
	parent, rank := "~", 0
	for {
		buckets, err := f.buckets(ctx, tx, group, parent, dir)
		if err != nil {
			return 0, false, err
		}
		found := false
		for _, bucket := range buckets {
			if !strings.HasPrefix(key, bucket.prefix) {
				rank += bucket.size
				continue
			}
			found = true
			if bucket.split != 0 {
				parent = bucket.prefix
				break
			}
			where, args := f.rowSQL()
			probe := append(append([]any(nil), group...), bucket.prefix, bucket.prefix+"~", key)
			var within int
			err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM plugin_collection_rank_rows WHERE `+collectionRankGroupWhere+
				" AND sort_key>=? AND sort_key<? AND sort_key"+op+"?"+where, append(probe, args...)...).Scan(&within)
			return rank + within, err == nil, err
		}
		if !found {
			return 0, false, nil
		}
	}
}
