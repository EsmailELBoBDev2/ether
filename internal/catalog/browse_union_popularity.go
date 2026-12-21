package catalog

import (
	"strings"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

func moviePopularityUnion(q core.BrowseQuery, filters []core.Filter) bool {
	if q.Sort != core.SortPopularity || !q.Desc || q.SortLastViewed || q.AfterKey != 0 ||
		len(q.SecondarySorts) != 0 || len(q.SortTerms) != 0 {
		return false
	}
	var broad, restricted bool
	for _, f := range filters {
		if f.Type != core.TypeMovie || f.IncludeKeys != nil {
			return false
		}
		if hasRestrictedCatalogueSources(f.CatalogueSources) {
			restricted = true
		} else {
			broad = true
		}
	}
	return broad && restricted
}

// moviePopularityRankPage reads current values from the scoped title index,
// which remains available after the catalogue rank swap. The index orders live
// popularity within each first character of the title. Seek from one character
// to the next and keep only the requested prefix from each. Every movie belongs
// to exactly one character, including titles with an empty name.
func (c *Catalog) moviePopularityRankPage(where string, values []any, prefix int) (string, []any) {
	from := " FROM catalog_titles t" + c.indexedBy(scopedNameRankIndex("title", 1))
	initial := scopedNameRankExpr("t.", "title", 1)
	// Repeat the partial index predicate explicitly on both engines.
	const movies = " WHERE t.type='movie' AND t.adult=0 AND t.type<>''"
	next := "SELECT " + initial + from + movies
	byInitial := " ORDER BY " + initial + " LIMIT 1"
	initials := "WITH RECURSIVE movie_initials(initial) AS (SELECT (" + next + byInitial + ")" +
		" UNION ALL SELECT (" + next + " AND " + initial + ">mi.initial" + byInitial + ")" +
		" FROM movie_initials mi WHERE mi.initial IS NOT NULL) "

	// Keep the full admission predicate inside the ordered read. In
	// PostgreSQL an exposed library OR can choose a bitmap and sort before
	// LIMIT, even when a prefix of the live index supplies the page.
	admission := " AND CASE WHEN " + strings.TrimPrefix(where, " WHERE ") + " THEN TRUE ELSE FALSE END"
	projection := "t.key AS rating_key, NULLIF(t.popularity,0) AS sort_value, t.sort_title"
	postgres := store.DialectOf(c.db) == store.Postgres
	var parts []string
	var args []any
	for _, op := range []string{">", "<", "="} {
		// Keep zero in its own range so missing popularity sorts last and
		// a long zero run never separates positive and negative reads.
		rangePage := from + movies + " AND " + initial + "=mi.initial AND t.popularity" + op + "0" +
			admission + " ORDER BY t.popularity DESC,t.key ASC LIMIT ?"
		if postgres {
			parts = append(parts, "SELECT p.* FROM movie_initials mi CROSS JOIN LATERAL (SELECT "+
				projection+rangePage+") p WHERE mi.initial IS NOT NULL")
		} else {
			// SQLite can supply the limited keys with a correlated list
			// query and fetch their rank projection by primary key.
			parts = append(parts, "SELECT "+projection+" FROM movie_initials mi CROSS JOIN catalog_titles t"+
				" WHERE mi.initial IS NOT NULL AND t.key IN (SELECT t.key"+rangePage+")")
		}
		args = append(args, values...)
		args = append(args, prefix)
	}
	return initials + strings.Join(parts, " UNION ALL "), args
}
