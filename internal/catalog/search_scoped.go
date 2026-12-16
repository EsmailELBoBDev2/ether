package catalog

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

func searchLibraryScope(ctx context.Context) (core.Filter, bool) {
	f, ok := core.SearchLibraryFilter(ctx)
	if !ok {
		f, ok = core.LibraryVisibilityScope(ctx)
	}
	return f, ok
}

// BrowseLibrarySearch keeps browse sorting, filters and totals for the
// console's in-library title search, including a submitted title and year.
func (c *Catalog) BrowseLibrarySearch(ctx context.Context, q core.BrowseQuery) (core.Page, error) {
	page, err := c.Browse(ctx, q)
	if err != nil || page.Total != 0 || len(page.Items) != 0 {
		return page, err
	}
	title, year := searchTitleYear(strings.TrimSpace(q.Filter.Query))
	if year == 0 || (len(q.Filter.Years) != 0 && !slices.Contains(q.Filter.Years, year)) {
		return page, nil
	}
	q.Filter.Query, q.Filter.Years = title, []int{year}
	return c.Browse(ctx, q)
}

// Children inherit library membership from their show. Owned libraries
// additionally require the corresponding local or downloaded file.
func (c *Catalog) scopedSearchMembership(ctx context.Context, scope core.Filter, kind core.MediaType) (string, []any, error) {
	child := kind == core.TypeSeason || kind == core.TypeEpisode
	scope.Type = kind
	if child {
		scope.Type = core.TypeShow
	}
	scope = c.viewerPaging(ctx, scope)
	where, args, err := c.browseWhereForCandidates(scope, localLibrarySource(scope) == "", browseAllTiers, c.config(), c.now().Unix(), false, true)
	if err != nil || !child {
		return where, args, err
	}
	where = "EXISTS (SELECT 1 FROM catalog_titles t WHERE t.key=child.show_key AND " + where + " LIMIT 1 OFFSET 0)"
	switch {
	case localLibrarySource(scope) != "":
		id, ok := parseLocalLibrarySource(localLibrarySource(scope))
		if !ok {
			return "1=0", nil, nil
		}
		where += " AND " + localChildMatched("child", kind)
		args = append(args, id)
	case arrLibrarySource(scope) != "":
		where += " AND " + arrChildDownloaded("child", "?", kind)
		args = append(args, arrLibrarySource(scope))
	}
	return where, args, nil
}

const (
	scopedSearchMemberLimit   = 5000
	scopedSearchFallbackLimit = 10000
	scopedSearchProbeBudget   = 4096
)

func (c *Catalog) scopedSearchTitleKeys(ctx context.Context, scope core.Filter, kind core.MediaType, query string, year, limit int, skipRelease bool, supplemental []core.RatingKey) ([]core.RatingKey, error) {
	defer core.MeasureSearch(ctx, "scoped_title_sql")()
	members, err := c.scopedSearchMembers(ctx, scope, kind)
	if err != nil {
		return nil, err
	}
	search := func(memberLimit int) ([]core.RatingKey, bool, error) {
		return c.queryScopedTitleKeys(ctx, scope, kind, query, year, limit, skipRelease, supplemental, members, memberLimit)
	}
	if ok, err := members.fits(ctx, c.db, scopedSearchMemberLimit); err != nil {
		return nil, err
	} else if ok {
		keys, overflow, err := search(scopedSearchMemberLimit)
		if err != nil || !overflow {
			return keys, err
		}
	}
	keys, capped, err := search(0)
	if err != nil || !capped || len(keys) >= limit {
		return keys, err
	}
	if ok, err := members.fits(ctx, c.db, scopedSearchFallbackLimit); err != nil {
		return nil, err
	} else if ok {
		full, overflow, err := search(scopedSearchFallbackLimit)
		if err != nil {
			return nil, err
		}
		if !overflow {
			return full, nil
		}
	}
	return keys, nil
}

func (c *Catalog) queryScopedTitleKeys(ctx context.Context, scope core.Filter, kind core.MediaType, query string, year, limit int, skipRelease bool, supplemental []core.RatingKey, members scopedMemberSource, memberLimit int) ([]core.RatingKey, bool, error) {
	where, membershipArgs, err := c.scopedSearchMembership(ctx, scope, kind)
	if err != nil {
		return nil, false, err
	}
	alias := "t"
	if kind == core.TypeSeason || kind == core.TypeEpisode {
		alias = "child"
	}
	var gateArgs []any
	if !skipRelease {
		if gate, args := c.searchGateConds(ctx, alias); gate != "" {
			where += " AND " + gate
			gateArgs = args
		}
	}
	yearless, titleYear := searchTitleYear(query)
	if year == 0 {
		year = titleYear
	}
	d := store.DialectOf(c.db)
	predicate := alias + ".key=m.key AND " + alias + ".type=? AND " + alias + ".adult=0 AND " + searchWithoutAlias(alias+".key")
	args := []any{string(kind)}
	ctes, capped := "", ""
	var candidateArgs []any
	if memberLimit > 0 {
		ctes, candidateArgs, capped = c.scopedMemberCTEs(members, kind, memberLimit)
		literal, values := scopedNameMatch(d, alias+".", query)
		if titleYear != 0 {
			yearMatch, yearArgs := scopedNameMatch(d, alias+".", yearless)
			literal = "(" + literal + " OR (" + alias + ".year=? AND " + yearMatch + "))"
			values = append(append(values, titleYear), yearArgs...)
		}
		if alias == "t" && len(supplemental) != 0 {
			literal = "(" + literal + " OR " + alias + ".key IN (" + scopedSearchJSONKeys(d) + "))"
			values = append(values, ratingKeyJSON(supplemental))
		}
		predicate += " AND " + literal
		args = append(args, values...)
	} else {
		ctes, candidateArgs, capped = c.scopedCatalogueCTEs(kind, query, yearless, titleYear, supplemental)
	}
	predicate += " AND " + where
	args = append(args, membershipArgs...)
	args = append(args, gateArgs...)
	from := "matches m CROSS JOIN catalog_titles AS " + alias + " NOT INDEXED WHERE " + predicate
	if d == store.Postgres {
		from = "matches m CROSS JOIN LATERAL (SELECT * FROM catalog_titles AS " + alias + " WHERE " + predicate + " OFFSET 0) AS " + alias
	}
	title := "lower(" + alias + ".title)"
	original := "lower(" + alias + ".original_title)"
	if !store.IsASCII(query) {
		fold := "unicode_lower"
		if d == store.Postgres {
			fold = "ether_search_lower"
		}
		title = fold + "(" + alias + ".title)"
		original = fold + "(" + alias + ".original_title)"
	}
	order := "ranked.exact_order,ranked.year_order,ranked.prefix_order,ranked.popularity DESC,ranked.key"
	q := "WITH " + ctes + `, ranked AS (
		SELECT ` + alias + `.key AS key, ` + alias + `.popularity AS popularity,
		 CASE WHEN (` + title + `=? OR ` + original + `=?) THEN 0 ELSE 1 END AS exact_order,
		 CASE WHEN ?>0 AND ` + alias + `.year=? THEN 0 ELSE 1 END AS year_order,
		 CASE WHEN (` + title + ` LIKE ? ESCAPE '\' OR ` + original + ` LIKE ? ESCAPE '\') THEN 1 ELSE 2 END AS prefix_order
		 FROM ` + from + " ORDER BY exact_order,year_order,prefix_order,popularity DESC,key LIMIT ?) " +
		"SELECT ranked.key, status.capped FROM (SELECT " + capped + " AS capped) status LEFT JOIN ranked ON TRUE ORDER BY " + order
	needle := strings.ToLower(query)
	prefix := escapeLike(needle) + "%"
	values := append(candidateArgs, needle, needle, year, year, prefix, prefix)
	values = append(values, args...)
	values = append(values, limit)
	rows, err := c.db.QueryContext(ctx, q, values...)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	var keys []core.RatingKey
	var overflow bool
	for rows.Next() {
		var key sql.NullInt64
		if err := rows.Scan(&key, &overflow); err != nil {
			return nil, false, err
		}
		if key.Valid {
			keys = append(keys, core.RatingKey(key.Int64))
		}
	}
	return keys, overflow, rows.Err()
}

func scopedSearchJSONKeys(d store.Dialect) string {
	if d == store.Postgres {
		return "SELECT CAST(value AS BIGINT) AS key FROM json_array_elements_text(CAST(? AS JSON))"
	}
	return "SELECT value AS key FROM json_each(?)"
}

// The caller already has a candidate row, so each alternative name lookup
// seeks the leading key of catalog_alt_titles(key,title).
func scopedNameMatch(d store.Dialect, alias, query string) (string, []any) {
	if d == store.Postgres {
		if store.IsASCII(query) {
			return postgresTitleMatchRow(alias, query, false)
		}
		needle := strings.ToLower(query)
		return "(strpos(ether_search_lower(" + alias + "title),?)>0 OR strpos(ether_search_lower(" + alias + "original_title),?)>0 OR EXISTS (" +
			"SELECT 1 FROM catalog_alt_titles a WHERE a.key=" + alias + "key AND strpos(ether_search_lower(a.title),?)>0))", []any{needle, needle, needle}
	}
	if !store.IsASCII(query) {
		needle := strings.ToLower(query)
		return "(instr(unicode_lower(" + alias + "title),?)>0 OR instr(unicode_lower(" + alias + "original_title),?)>0 OR EXISTS (" +
			"SELECT 1 FROM catalog_alt_titles a WHERE a.key=" + alias + "key AND instr(unicode_lower(a.title),?)>0))", []any{needle, needle, needle}
	}
	like := "%" + escapeLike(query) + "%"
	return "(" + alias + "title LIKE ? ESCAPE '\\' OR " + alias + "original_title LIKE ? ESCAPE '\\' OR EXISTS (" +
		"SELECT 1 FROM catalog_alt_titles a WHERE a.key=" + alias + "key AND a.title LIKE ? ESCAPE '\\'))", []any{like, like, like}
}

type scopedMatchArm struct {
	query      string
	args       []any
	lookup     string
	lookupArgs []any
	year       int
}

// Give each index stream a share of the budget before deduplication, title
// lookups, or membership. Exact names and the ranked lexicon each get their
// own window so a broad literal match cannot consume their budget.
func (c *Catalog) scopedCatalogueCTEs(kind core.MediaType, query, yearless string, titleYear int, supplemental []core.RatingKey) (string, []any, string) {
	d := store.DialectOf(c.db)
	exact := c.scopedPrefixArms(kind, query, true, 0)
	literal := c.scopedLiteralArms(kind, query)
	if titleYear != 0 {
		exact = append(exact, c.scopedPrefixArms(kind, yearless, true, titleYear)...)
		for _, arm := range c.scopedLiteralArms(kind, yearless) {
			arm.year = titleYear
			literal = append(literal, arm)
		}
	}
	// searchKeys yields ranked hits first, then bounded substring hits.
	const supplementalLimit = 2 * searchMaxCandidates
	supplementalCapped := len(supplemental) > supplementalLimit
	supplemental = supplemental[:min(len(supplemental), supplementalLimit)]
	left := scopedSearchProbeBudget - len(supplemental)
	exactLimit := min(128, left/(len(exact)+len(literal)))
	literalLimit := (left - exactLimit*len(exact)) / len(literal)
	var ctes, matches, overflow []string
	var args, matchArgs []any
	for i, arm := range append(exact, literal...) {
		// One row in each window is reserved to detect truncation.
		budget := literalLimit
		if i < len(exact) {
			budget = exactLimit
		}
		name := fmt.Sprintf("name_matches_%d", i)
		ctes = append(ctes, name+" AS MATERIALIZED ("+arm.query+" LIMIT ?)")
		args = append(args, arm.args...)
		args = append(args, budget)
		overflow = append(overflow, fmt.Sprintf("EXISTS (SELECT 1 FROM %s LIMIT 1 OFFSET %d)", name, budget-1))
		match := "SELECT n.key FROM " + name + " n"
		if arm.lookup != "" {
			match = fmt.Sprintf(arm.lookup, name)
			matchArgs = append(matchArgs, arm.lookupArgs...)
		}
		if arm.year != 0 {
			// Only the bounded stream reaches this year lookup.
			match = "SELECT y.key FROM (" + match + ") y WHERE EXISTS (SELECT 1 FROM catalog_titles yr WHERE yr.key=y.key AND yr.year=" + fmt.Sprint(arm.year) + " LIMIT 1 OFFSET 0)"
		}
		matches = append(matches, match)
	}
	args = append(args, matchArgs...)
	if len(supplemental) != 0 {
		match := "SELECT s.key FROM (" + scopedSearchJSONKeys(d) + ") s"
		args = append(args, ratingKeyJSON(supplemental))
		if kind == core.TypeSeason || kind == core.TypeEpisode {
			predicate, values := scopedNameMatch(d, "a.", query)
			match += " WHERE EXISTS (SELECT 1 FROM catalog_titles a WHERE a.key=s.key AND " + predicate + " LIMIT 1 OFFSET 0)"
			args = append(args, values...)
		}
		matches = append(matches, match)
	}
	if supplementalCapped {
		overflow = append(overflow, "TRUE")
	}
	ctes = append(ctes, "matches AS MATERIALIZED ("+strings.Join(matches, " UNION ")+")")
	return strings.Join(ctes, ", "), args, strings.Join(overflow, " OR ")
}

// Keep separate streams for the title, original title, and alternate names.
// Taking rows in index order avoids a catalogue-wide popularity sort. The
// ranked lexicon supplements these streams and the final sort uses the
// original scoped order over the surviving members.
func (c *Catalog) scopedLiteralArms(kind core.MediaType, query string) []scopedMatchArm {
	d := store.DialectOf(c.db)
	if d == store.SQLite && (sqliteTrigramMatch(query) || !store.IsASCII(query) && utf8.RuneCountInString(query) >= 3) && !strings.ContainsRune(query, 0) {
		needle := strings.ToLower(query)
		runes := []rune(needle)
		// detail=column accepts individual trigrams. Intersect trigrams
		// across the term before admitting row IDs, then verify the full
		// substring only on those bounded rows.
		last := len(runes) - 3
		var grams []string
		for _, offset := range []int{0, last / 2, last} {
			gram := "\"" + strings.ReplaceAll(string(runes[offset:offset+3]), "\"", "\"\"") + "\""
			if !slices.Contains(grams, gram) {
				grams = append(grams, gram)
			}
		}
		trigrams := strings.Join(grams, " AND ")
		fold := "lower"
		if !store.IsASCII(query) {
			fold = "unicode_lower"
		}
		var arms []scopedMatchArm
		for _, col := range []string{"title", "original_title"} {
			arms = append(arms, scopedMatchArm{
				query:      "SELECT rowid AS key FROM catalog_titles_fts WHERE catalog_titles_fts MATCH ?",
				args:       []any{col + " : (" + trigrams + ")"},
				lookup:     "SELECT t.key FROM %s n CROSS JOIN catalog_titles t NOT INDEXED WHERE t.key=n.key AND instr(" + fold + "(t." + col + "),?)>0",
				lookupArgs: []any{needle},
			})
		}
		return append(arms, scopedMatchArm{
			query:      "SELECT rowid AS key FROM catalog_alt_titles_fts WHERE catalog_alt_titles_fts MATCH ?",
			args:       []any{trigrams},
			lookup:     "SELECT a.key FROM %s n CROSS JOIN catalog_alt_titles a WHERE a.rowid=n.key AND instr(" + fold + "(a.title),?)>0",
			lookupArgs: []any{needle},
		})
	}
	folded := c.pgSearchReady.Load() && !store.IsASCII(query)
	if d == store.Postgres && (folded && postgresTitleHasTrigrams(query, true) || hasSearchTrigram(query)) {
		primary, alternate, primaryArgs, alternateArgs := postgresTitlePredicates("", query, folded)
		return []scopedMatchArm{
			{query: "SELECT key FROM catalog_titles WHERE " + primary, args: primaryArgs},
			{query: "SELECT a.key FROM catalog_alt_titles a WHERE " + alternate, args: alternateArgs},
		}
	}
	return c.scopedPrefixArms(kind, query, false, 0)
}

func (c *Catalog) scopedPrefixArms(kind core.MediaType, query string, exact bool, year int) []scopedMatchArm {
	needle := strings.ToLower(query)
	needles := []string{needle}
	if store.DialectOf(c.db) == store.SQLite && !store.IsASCII(query) && utf8.RuneCountInString(query) < 3 {
		// SQLite LOWER only changes ASCII. Seek each short Unicode case
		// variant with the same index, including on a cold catalogue.
		needles = []string{""}
		for _, r := range needle {
			var next []string
			for _, prefix := range needles {
				next = append(next, prefix+string(r))
				for folded := unicode.SimpleFold(r); folded != r; folded = unicode.SimpleFold(folded) {
					if folded > unicode.MaxASCII {
						next = append(next, prefix+string(folded))
					}
				}
			}
			needles = next
		}
	}
	var arms []scopedMatchArm
	for _, needle := range needles {
		for i, col := range []string{"title", "original_title"} {
			index := []string{"catalog_titles_type_lower_title", "catalog_titles_type_lower_original"}[i]
			expr := "lower(" + col + ")"
			part := "SELECT key FROM catalog_titles" + c.indexedBy(index) + " WHERE type=? AND " + expr
			args := []any{string(kind), needle}
			if exact {
				part += "=?"
				if year != 0 {
					part += " AND year=?"
					args = append(args, year)
				}
			} else {
				part += ">=?"
				if upper := searchPrefixUpperBound(needle); upper != "" {
					part += " AND " + expr + "<?"
					args = append(args, upper)
				}
				part += ` AND ` + expr + ` LIKE ? ESCAPE '\'`
				args = append(args, escapeLike(needle)+"%")
			}
			arms = append(arms, scopedMatchArm{query: part, args: args})
		}
	}
	return arms
}

func searchPrefixUpperBound(needle string) string {
	runes := []rune(needle)
	for i := len(runes) - 1; i >= 0; i-- {
		next := runes[i] + 1
		if next == 0xD800 {
			next = 0xE000
		}
		if next <= unicode.MaxRune {
			runes[i] = next
			return string(runes[:i+1])
		}
	}
	return ""
}

func hasSearchTrigram(query string) bool {
	run := 0
	for _, r := range query {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			run++
			if run == 3 {
				return true
			}
		} else {
			run = 0
		}
	}
	return false
}
