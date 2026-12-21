package catalog

import (
	"context"
	"strings"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/contentrating"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

func (c *Catalog) useSQLiteLabelledMoviePage(ctx context.Context, q core.BrowseQuery) bool {
	f := q.Filter
	return store.DialectOf(c.db) == store.SQLite && f.Type == core.TypeMovie && len(f.IncludeCollectionNames) > 0 &&
		f.IncludeKeys == nil && f.CollectionMembers == 0 && !ownedLibrarySource(f) && !hasRestrictedCatalogueSources(f.CatalogueSources) &&
		!f.LocalOnly && !f.LocalFileAdded && f.Topic == "" && q.AfterKey == 0 && !q.SortLastViewed &&
		q.Sort != core.SortUpdated && len(q.SortTerms) == 0 && q.ListRows == nil &&
		!(q.NoTotal && q.CheapTotal) && !core.BoundedItemTotals(ctx)
}

type sqliteLabelledMovies struct {
	with, from, where string
	args              []any
}

// Find candidate keys from the live grants before visiting rank or applying
// the remaining browse predicates. The named-title arm still needs a movie
// range read because the folded name has no SQLite index.
func (c *Catalog) sqliteMovieLabelScope(f core.Filter, where string, args []any, nowTS int64) sqliteLabelledMovies {
	allow, labelArgs := sqliteMovieLabelPostings("movie_allow", f.IncludeCollectionNames, c.ownerCollectionLabels)
	ctes := allow
	grants := `SELECT key FROM movie_allow_tags
		UNION SELECT t.key FROM movie_allow_tags g
		CROSS JOIN catalog_titles t ON t.show_key=g.key WHERE t.type='movie'`
	if c.ownerCollectionLabels {
		// Owner collection membership uses the title key only if it has no
		// show key. Tags can match either key regardless.
		grants += `
		UNION SELECT t.key FROM movie_allow_members g
		CROSS JOIN catalog_titles t ON t.key=g.key WHERE t.type='movie' AND t.show_key=0
		UNION SELECT t.key FROM movie_allow_members g
		CROSS JOIN catalog_titles t ON t.show_key=g.key WHERE t.type='movie' AND g.key<>0`
	}

	var denyArgs []any
	if len(f.ExcludeCollectionNames) > 0 {
		deny, bind := sqliteMovieLabelPostings("movie_deny", f.ExcludeCollectionNames, c.ownerCollectionLabels)
		ctes += ", " + deny
		labelArgs = append(labelArgs, bind...)
		match, bind := store.FoldInSQL(store.SQLite, "TRIM(t.collection_name)", foldedMovieLabels(f.ExcludeCollectionNames))
		denyArgs = bind
		where += " AND (NOT (" + match + ") OR TRIM(t.collection_name)='')" +
			" AND t.key NOT IN (SELECT key FROM movie_deny_tags)" +
			" AND t.show_key NOT IN (SELECT key FROM movie_deny_tags)"
		if c.ownerCollectionLabels {
			where += " AND (CASE WHEN t.show_key<>0 THEN t.show_key ELSE t.key END) NOT IN (SELECT key FROM movie_deny_members)"
		}
	}

	// These bounds are already required by browseConditions. Apply them
	// before matching names as well to narrow the one title range read.
	bounds := "t.type='movie' AND t.adult=0"
	if f.KnownAddedDate {
		bounds += " AND t.release_known=1 AND t.released_ts<=?"
		labelArgs = append(labelArgs, nowTS)
	}
	if level := contentrating.EnforceLevelOf(f.MaxContentRating); level != contentrating.Unrated {
		bounds += " AND t.content_rating_rank>0 AND t.content_rating_rank<=?"
		labelArgs = append(labelArgs, int(level))
	}
	match, nameArgs := store.FoldInSQL(store.SQLite, "TRIM(t.collection_name)", foldedMovieLabels(f.IncludeCollectionNames))
	// The unnamed fallback depends on global use of the allowed tags,
	// including tag keys outside this library or with no catalogue row.
	ctes += `, labelled_movies AS MATERIALIZED (` + grants + `
		UNION SELECT t.key FROM catalog_titles t WHERE ` + bounds + ` AND (` + match + `
			OR (TRIM(t.collection_name)='' AND NOT EXISTS (SELECT 1 FROM movie_allow_tags)))
	)`
	labelArgs = append(labelArgs, nameArgs...)
	labelArgs = append(labelArgs, args...)
	labelArgs = append(labelArgs, denyArgs...)
	return sqliteLabelledMovies{
		with:  "WITH " + ctes,
		from:  " FROM labelled_movies candidate CROSS JOIN catalog_titles t ON t.key=candidate.key",
		where: " WHERE " + where,
		args:  labelArgs,
	}
}

func foldedMovieLabels(labels []string) []string {
	folded := make([]string, len(labels))
	for i, label := range labels {
		folded[i] = strings.ToLower(strings.TrimSpace(label))
	}
	return folded
}

func sqliteMovieLabelPostings(prefix string, labels []string, ownerCollections bool) (string, []any) {
	folded := foldedMovieLabels(labels)
	ctes := prefix + "_tags AS MATERIALIZED (SELECT DISTINCT key FROM catalog_owner_tags WHERE tag IN (" + placeholders(len(folded)) + "))"
	args := make([]any, 0, len(folded)*2)
	for _, label := range folded {
		args = append(args, label)
	}
	if ownerCollections {
		match, bind := store.FoldInSQL(store.SQLite, "TRIM(json_extract(cs.spec_json, '$.name'))", folded)
		ctes += ", " + prefix + `_members AS MATERIALIZED (
			SELECT DISTINCT cm.key FROM collections_specs cs
			CROSS JOIN collections_members cm ON cm.spec_id=cs.id
			WHERE cs.owner_user_id=0 AND cs.builtin=0 AND ` + match + ` AND cm.shared=1
		)`
		args = append(args, bind...)
	}
	return ctes, args
}

func (s sqliteLabelledMovies) countSQL() string {
	return s.with + " SELECT COUNT(*)" + s.from + s.where
}

func (c *Catalog) sqliteMovieLabelPageSQL(s sqliteLabelledMovies, q core.BrowseQuery, cfg config.Catalog) string {
	selectKeys := "SELECT t.key AS page_key"
	order := browseOrder(q) + browseKeyOrder("t", q)
	outerOrder := order
	if c.canRankPage(q, core.TypeMovie) {
		// Preserve the live copy's stored rank and guards. Keep the key
		// lookup as the rank access path even when the type index is present.
		s.from += " CROSS JOIN catalog_rank r ON r.key=t.key"
		s.where += " AND +r.type='movie' AND +r.adult=0"
		if !cfg.ShowUpcomingMovies || q.Filter.RuleVisibility != "" {
			s.where += " AND +r.browsable=1"
		}
		dir := " ASC"
		if q.Sort == core.SortPopularity && !q.Desc {
			dir = " DESC"
		}
		selectKeys += ", r.rk AS page_rank"
		order = "r.rk" + dir + ", t.key ASC"
		outerOrder = "p.page_rank" + dir + ", p.page_key ASC"
	}
	return s.with + ", page AS (" + selectKeys + s.from + s.where + " ORDER BY " + order + " LIMIT ? OFFSET ?)" +
		" SELECT " + prefixedCols("t") + " FROM page p CROSS JOIN catalog_titles t ON t.key=p.page_key ORDER BY " + outerOrder
}
