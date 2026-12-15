package pluginitems

import (
	"context"
	"strings"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

// TitleBrowseRank uses the same scope and predicates as Browse. The root
// catalogue owns the ordering and offset across plugin and catalogue rows.
func (s *Service) TitleBrowseRank(ctx context.Context, q BrowseQuery, sort core.SortOrder, durationFields []string) (core.TitleBrowseRank, error) {
	col, kind, desc, defaultDesc := parseBrowseSort(q)
	// Keep viewer-state candidate predicates inside the WHERE rather than
	// creating a separate driver. The union needs a self-contained SELECT.
	q.seek = true
	plan, err := s.buildBrowsePlan(ctx, q, "", q.Level, col, kind, desc, defaultDesc, q.Limit, browseTallyInfo{})
	if err != nil || plan.empty {
		return core.TitleBrowseRank{}, err
	}
	isPG := store.DialectOf(s.db) == store.Postgres
	from := "plugin_items i"
	where, args := plan.fullWhereAndArgs()
	sortTitle := "i.sort_title"
	key := memberKeySQL(q.CollectionID > 0)
	if q.CollectionID > 0 {
		from = collectionIndexSource(isPG, "")
		predicate, values := collectionPredicate(q.CollectionID, q.LibraryID)
		where, args = predicate+" AND "+plan.baseWhere, append(values, plan.baseArgs...)
		sortTitle = "r.sort_title"
	}
	value := key
	switch sort {
	case core.SortTitle:
		value = sortTitle
	case core.SortAdded:
		value = "NULLIF(i.added_at,0)"
	case core.SortReleased:
		value = core.ReleaseDateSQL("i.released")
	case core.SortYear:
		value = "NULLIF(i.year,0)"
	case core.SortRating:
		value = "NULLIF(i.rating,0)"
	case core.SortPopularity:
		value = positiveRankField(isPG, []string{"popularity", "fans", "listeners"}, false)
	case core.SortDuration:
		value = positiveRankField(isPG, durationFields, true)
	case core.SortUpdated:
		value = "i.updated_at"
	case core.SortPlayed, core.SortLastViewed:
		value = "(SELECT w.last_viewed_at FROM state_watch w WHERE w.user_id=? AND w.rating_key=" + key + " AND w.last_viewed_at>0)"
		args = append([]any{plan.viewerID}, args...)
	}
	return core.TitleBrowseRank{
		SQL:  "SELECT " + key + " AS rating_key, " + value + " AS sort_value, " + sortTitle + " AS sort_title FROM " + from + " WHERE " + where,
		Args: args,
	}, nil
}

// Project reads positive popularity and duration values from the stored JSON.
// It ignores unusable values and tries the next declared field.
func positiveRankField(postgres bool, fields []string, integral bool) string {
	values := make([]string, 0, len(fields)+1)
	for _, field := range fields {
		// Field keys come from validated manifests. Quote the SQL literal and
		// address the exact top-level key, including keys containing dots.
		literal := "'" + strings.ReplaceAll(field, "'", "''") + "'"
		path := "'$.\"" + strings.ReplaceAll(field, "'", "''") + "\"'"
		raw := "CAST(json_extract(i.fields," + path + ") AS DOUBLE PRECISION)"
		if postgres {
			raw = "CASE WHEN (i.fields::jsonb ->> " + literal + ") ~ '^[[:space:]]*[+]?[0-9]+([.][0-9]+)?([eE][+-]?[0-9]+)?[[:space:]]*$' THEN CAST(i.fields::jsonb ->> " + literal + " AS DOUBLE PRECISION) END"
		}
		valid := "(" + raw + ")>0"
		if integral {
			valid += " AND (" + raw + ")<9223372036854775807 AND (" + raw + ")=CAST((" + raw + ") AS BIGINT)"
		}
		values = append(values, "CASE WHEN "+valid+" THEN ("+raw+") END")
	}
	// Give a completely undated/unranked source a concrete numeric type.
	values = append(values, "CAST(NULL AS DOUBLE PRECISION)")
	if len(values) == 1 {
		return values[0]
	}
	return "COALESCE(" + strings.Join(values, ",") + ")"
}
