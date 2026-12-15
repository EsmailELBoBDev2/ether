package pluginitems

import (
	"context"
	"strconv"
	"strings"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

// TitleBrowseRank uses the same scope and predicates as Browse. The root
// catalogue owns the ordering and offset across plugin and catalogue rows.
func (s *Service) TitleBrowseRank(ctx context.Context, q BrowseQuery, sort core.SortOrder, durationFields []string, resumable bool, policies ...TitleRankPolicy) (core.TitleBrowseRank, error) {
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
	if resumable {
		where += " AND EXISTS (SELECT 1 FROM state_watch w WHERE w.user_id=? AND w.rating_key=" + key + " AND w.view_offset_ns>0)"
		args = append(append([]any(nil), args...), plan.viewerID)
	}
	popularity := positiveRankField(isPG, []string{"popularity", "fans", "listeners"}, false)
	duration := positiveRankField(isPG, durationFields, true)
	parentTitle := "COALESCE((SELECT lower(parent.title) FROM plugin_items parent WHERE parent.item_ref=i.parent_ref),'')"
	parentKey := "COALESCE((SELECT " + pluginRatingKeySQL("parent.seq") + " FROM plugin_items parent WHERE parent.item_ref=i.parent_ref),0)"
	index := "i.browse_item_index"
	if q.CollectionID > 0 {
		parentTitle = "CASE WHEN r.part_key>0 THEN lower(i.title) ELSE " + parentTitle + " END"
		parentKey = "CASE WHEN r.part_key>0 THEN " + pluginRatingKeySQL("i.seq") + " ELSE " + parentKey + " END"
		index = "CASE WHEN r.part_key>0 THEN r.idx ELSE " + index + " END"
	}
	cacheArgs := append([]any(nil), args...)
	for _, policy := range policies {
		predicate, bind := policy.predicate(store.DialectOf(s.db), key, popularity, duration)
		if predicate == "0=1" {
			return core.TitleBrowseRank{}, nil
		}
		where += " AND (" + predicate + ")"
		args = append(append([]any(nil), args...), bind...)
		if policy.Viewer.DigitalOnly {
			policy.Viewer.Now = policy.Viewer.Now / 60 * 60
			policy.Viewer.ReleaseCutoff = policy.Viewer.ReleaseCutoff / 60 * 60
			_, bind = policy.predicate(store.DialectOf(s.db), key, popularity, duration)
		}
		cacheArgs = append(cacheArgs, bind...)
	}
	membershipArgs := args
	membershipSQL := "SELECT " + key + " AS rating_key FROM " + from + " WHERE " + where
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
		value = popularity
	case core.SortDuration:
		value = duration
	case core.SortIndex:
		value = core.TitleIndexOrderSQL(isPG, parentTitle, parentKey, "i.browse_disc", index, sortTitle)
	case core.SortUpdated:
		value = "i.updated_at"
	case core.SortPlayed, core.SortLastViewed:
		value = "(SELECT w.last_viewed_at FROM state_watch w WHERE w.user_id=? AND w.rating_key=" + key + " AND w.last_viewed_at>0)"
		args = append([]any{plan.viewerID}, args...)
	}
	return core.TitleBrowseRank{
		SQL:           "SELECT " + key + " AS rating_key, " + value + " AS sort_value, " + sortTitle + " AS sort_title FROM " + from + " WHERE " + where,
		Args:          args,
		MembershipSQL: membershipSQL, MembershipArgs: membershipArgs, CacheArgs: cacheArgs,
		PluginLibrary: q.LibraryID, CollectionID: q.CollectionID,
	}, nil
}

// positiveRankField mirrors the first positive projected popularity or
// duration field. Legacy numeric strings are stored alongside JSON numbers.
func positiveRankField(postgres bool, fields []string, integral bool) string {
	values := make([]string, 0, len(fields)+1)
	for _, field := range fields {
		literal := "'" + strings.ReplaceAll(field, "'", "''") + "'"
		path := "'" + strings.ReplaceAll("$."+strconv.Quote(field), "'", "''") + "'"
		text := "trim(CAST(json_extract(i.fields," + path + ") AS TEXT))"
		raw := "CASE WHEN json_valid(" + text + ") THEN CASE WHEN json_type(" + text + ") IN ('integer','real') THEN CAST(" + text + " AS DOUBLE PRECISION) END END"
		if postgres {
			text = "trim(i.fields::jsonb ->> " + literal + ")"
			raw = "CASE WHEN " + text + " ~ '^[+]?[0-9]{1,300}([.][0-9]{1,300})?([eE][+-]?[0-9]{1,3})?$' THEN CAST(" + text + " AS NUMERIC) END"
		}
		value := "CASE WHEN (" + raw + ")>0 THEN (" + raw + ") END"
		if integral {
			test := "CAST((" + raw + ") AS BIGINT)"
			if postgres {
				test = "trunc(" + raw + ")"
			}
			value = "CASE WHEN (" + raw + ") BETWEEN 1 AND 9223372036854775806 THEN CASE WHEN (" + raw + ")=" + test + " THEN (" + raw + ") END END"
		}
		values = append(values, value)
	}
	if len(values) == 0 {
		return "CAST(NULL AS DOUBLE PRECISION)"
	}
	if len(values) == 1 {
		return values[0]
	}
	return "COALESCE(" + strings.Join(values, ",") + ")"
}
