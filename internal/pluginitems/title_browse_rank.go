package pluginitems

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/libraryfilter"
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
		key = "r.rating_key"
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
	baseWhere := plan.baseWhere
	tallyScope := baseWhere == "i.library_id = ?" ||
		baseWhere == "i.library_id = ? AND i.level = ?" ||
		(len(q.Levels) > 0 && baseWhere == "i.library_id = ? AND i.level IN ("+store.Placeholders(len(q.Levels))+")")
	tallyScope = tallyScope && !resumable && (where == baseWhere || q.CollectionID > 0)
	cacheArgs := append([]any(nil), args...)
	var boundarySQL string
	var boundaryArgs []any
	for _, policy := range policies {
		predicate, bind := policy.predicate(store.DialectOf(s.db), key, popularity, duration)
		if predicate == "0=1" {
			return core.TitleBrowseRank{}, nil
		}
		if policy.Viewer.DigitalOnly && len(policy.LevelTypes[core.TypeMovie]) > 0 {
			static := policy
			static.Viewer.DigitalOnly = false
			staticSQL, staticArgs := static.predicate(store.DialectOf(s.db), key, popularity, duration)
			boundaryWhere := where + " AND (" + staticSQL + ")"
			boundaryBind := append(append([]any(nil), args...), staticArgs...)
			boundarySQL, boundaryArgs = pluginReleaseBoundary(from, boundaryWhere, boundaryBind, policy, boundarySQL, boundaryArgs)
		}
		where += " AND (" + predicate + ")"
		args = append(append([]any(nil), args...), bind...)
		if policy.Viewer.DigitalOnly {
			policy.Viewer.ReleaseCutoff -= policy.Viewer.Now
			policy.Viewer.Now = 0
			_, bind = policy.predicate(store.DialectOf(s.db), key, popularity, duration)
		}
		passive := policy
		passive.Viewer = libraryfilter.PluginTitlePolicy{}
		levelFilter, _ := passive.predicate(store.DialectOf(s.db), key, popularity, duration)
		tallyScope = tallyScope && predicate == levelFilter
		cacheArgs = append(cacheArgs, bind...)
	}
	membershipArgs := args
	membershipSQL := "SELECT " + key + " AS rating_key FROM " + from + " WHERE " + where
	lookup := fmt.Sprintf("i.seq=candidate.rating_key-%d", core.PluginKeyOffset)
	if q.CollectionID > 0 {
		lookup = "r.rating_key=candidate.rating_key"
	}
	rank := core.TitleBrowseRank{
		MembershipSQL: membershipSQL, MembershipArgs: membershipArgs, CacheArgs: cacheArgs,
		LookupSQL:     "SELECT 1 FROM " + from + " WHERE " + where + " AND " + lookup + " LIMIT 1 OFFSET 0",
		PluginLibrary: q.LibraryID, CollectionID: q.CollectionID,
		BoundarySQL: boundarySQL, BoundaryArgs: boundaryArgs,
	}
	// Scope equality is only used for whole items. Their projected key and
	// source facts are identical in every pick of that item.
	if q.TitleFilter == nil || (q.TitleFilter.MinRuntime == 0 && q.TitleFilter.MaxRuntime == 0) {
		scopeWhere, scopeArgs := where, cacheArgs
		if q.CollectionID > 0 {
			predicate, _ := collectionPredicate(q.CollectionID, q.LibraryID)
			scopeWhere, scopeArgs = strings.TrimPrefix(where, predicate+" AND "), cacheArgs[2:]
			scopeWhere = strings.NewReplacer(memberKeySQL(true), pluginRatingKeySQL("i.seq"), "r.rating_key", pluginRatingKeySQL("i.seq"),
				"r.rating_level", "i.rating_level", "r.sort_title", "i.sort_title").Replace(scopeWhere)
		}
		scopeWhere, scopeArgs = titleRankWholeItemLevels(q, scopeWhere, scopeArgs, policies)
		encoded, err := json.Marshal(scopeArgs)
		if err == nil {
			rank.WholeItemScope = scopeWhere + "\n" + string(encoded)
		}
	}
	if tallyScope {
		tallyTable := "plugin_item_tally"
		tallyWhere := where
		if q.CollectionID > 0 {
			tallyTable = "plugin_collection_tallies"
			tallyWhere = strings.Replace(tallyWhere, " AND r.live=1", "", 1)
		}
		tallyWhere = strings.NewReplacer("r.", "tally.", "i.", "tally.").Replace(tallyWhere)
		count := "SELECT SUM(n) FROM " + tallyTable + " tally WHERE " + tallyWhere
		if q.CollectionID > 0 {
			count = "SELECT COALESCE(SUM(total),0) FROM " + tallyTable + " tally WHERE " + tallyWhere
			rank.CountSQL = count
		} else {
			// Raw imports may predate the tally. Fall back to the exact
			// scope when no matching tally is available.
			rank.CountSQL = "SELECT COALESCE((" + count + "), (SELECT COUNT(*) FROM (" + membershipSQL + ") untallied))"
			rank.CountArgs = append(append([]any(nil), membershipArgs...), membershipArgs...)
		}
	}
	value := key
	switch sort {
	case core.SortTitle:
		value = sortTitle
	case core.SortAdded:
		value = "NULLIF(i.added_at,0)"
		if q.CollectionID > 0 {
			value = "NULLIF(r.added_at,0)"
		}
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
	selectRank := "SELECT " + key + " AS rating_key, " + value + " AS sort_value, " + sortTitle + " AS sort_title FROM "
	rank.Args = args
	rank.SQL = selectRank + titleRankIndexSource(isPG, q.CollectionID > 0, sort, desc, from) + " WHERE " + where
	rank.LookupRankSQL = selectRank + from + " WHERE " + where + " AND " + lookup
	if q.CollectionID > 0 {
		rank.PartsSQL = selectRank + from + " WHERE " + where + " AND r.part_key>0"
		rank.PartsCountSQL = membershipSQL + " AND r.part_key>0"
	}
	return rank, nil
}

// A recursive collection can browse all levels while the source passes a
// level explicitly. The projected type policy already restricts the same
// rows when every one of its levels is in the explicit list.
func titleRankWholeItemLevels(q BrowseQuery, where string, args []any, policies []TitleRankPolicy) (string, []any) {
	levels := q.Levels
	clause := ""
	switch {
	case len(levels) > 0:
		clause = " AND i.level IN (" + store.Placeholders(len(levels)) + ")"
	case q.Level != "":
		levels = []string{q.Level}
		clause = " AND i.level = ?"
	default:
		return where, args
	}
	for _, policy := range policies {
		matched := true
		for _, allowed := range policy.LevelTypes {
			for _, level := range allowed {
				matched = matched && level != "" && slices.Contains(levels, level)
			}
		}
		const scope = "i.library_id = ?"
		if matched && strings.HasPrefix(where, scope+clause) {
			return scope + strings.TrimPrefix(where, scope+clause), append([]any{args[0]}, args[1+len(levels):]...)
		}
	}
	if len(levels) == 1 && q.Level == "" {
		return strings.Replace(where, clause, " AND i.level = ?", 1), args
	}
	return where, args
}

func pluginReleaseBoundary(from, where string, bind []any, policy TitleRankPolicy, query string, args []any) (string, []any) {
	v := policy.Viewer
	levels := policy.LevelTypes[core.TypeMovie]
	scope := " FROM " + from + " WHERE " + where + " AND i.released>0"
	if !slices.Contains(levels, "") {
		scope += " AND i.level IN (" + store.Placeholders(len(levels)) + ")"
		for _, level := range levels {
			bind = append(bind, level)
		}
	}
	parts := []string{"SELECT MIN(i.released)+? AS boundary" + scope + " AND i.released>=?"}
	bound := append([]any{v.Now - v.ReleaseCutoff + 1}, bind...)
	bound = append(bound, v.ReleaseCutoff)
	if v.AllowUpcoming {
		parts = append(parts, "SELECT MIN(i.released) AS boundary"+scope+" AND i.released>?")
		bound = append(append(bound, bind...), v.Now)
	}
	if query != "" {
		parts = append(parts, "SELECT ("+query+") AS boundary")
		bound = append(bound, args...)
	}
	return "SELECT MIN(boundary) FROM (" + strings.Join(parts, " UNION ALL ") + ") transitions", bound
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
