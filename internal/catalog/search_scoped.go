package catalog

import (
	"context"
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

// scopedSearchTitleKeys starts with title-index matches and probes membership
// before taking the window. Supplemental lexicon keys retain spelling,
// franchise and token matches beyond the SQL literal matcher.
func (c *Catalog) scopedSearchTitleKeys(ctx context.Context, scope core.Filter, kind core.MediaType, query string, year, limit int, skipRelease bool, supplemental []core.RatingKey) ([]core.RatingKey, error) {
	defer core.MeasureSearch(ctx, "scoped_title_sql")()
	where, membershipArgs, err := c.scopedSearchMembership(ctx, scope, kind)
	if err != nil {
		return nil, err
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
	matches, args := c.scopedSearchTitleMatches(kind, query)
	yearlessTitle, titleYear := searchTitleYear(query)
	if titleYear != 0 {
		// Keep literal numeric titles as well as matches for "Title (year)".
		yearless, yearlessArgs := c.scopedSearchTitleMatches(kind, yearlessTitle)
		matches += " UNION SELECT y.key FROM (" + yearless + ") y WHERE EXISTS (SELECT 1 FROM catalog_titles yr WHERE yr.key=y.key AND yr.year=? LIMIT 1 OFFSET 0)"
		args = append(args, yearlessArgs...)
		args = append(args, titleYear)
		if year == 0 {
			year = titleYear
		}
	}
	d := store.DialectOf(c.db)
	if len(supplemental) > 0 {
		keys := "SELECT value AS key FROM json_each(?)"
		if d == store.Postgres {
			keys = "SELECT CAST(value AS BIGINT) AS key FROM json_array_elements_text(CAST(? AS JSON))"
		}
		matches += " UNION SELECT s.key FROM (" + keys + ") s"
		args = append(args, ratingKeyJSON(supplemental))
		if alias == "child" {
			literal, literalArgs := c.titleMatch("", query)
			matches += " WHERE EXISTS (SELECT 1 FROM catalog_titles WHERE catalog_titles.key=s.key AND " + literal + " LIMIT 1 OFFSET 0)"
			args = append(args, literalArgs...)
		}
	}
	predicate := alias + ".key=m.key AND " + alias + ".type=? AND " + alias + ".adult=0 AND " + searchWithoutAlias(alias+".key") + " AND " + where
	from := "matches m CROSS JOIN catalog_titles AS " + alias + " NOT INDEXED WHERE " + predicate
	if d == store.Postgres {
		// Keep the primary-key and membership probes inside the loop over
		// title matches even when the library has many members.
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
	q := "WITH matches(key) AS (" + matches + ") SELECT " + alias + ".key FROM " + from +
		` ORDER BY CASE WHEN (` + title + `=? OR ` + original + `=?) THEN 0 ELSE 1 END,
		 CASE WHEN ?>0 AND ` + alias + `.year=? THEN 0 ELSE 1 END,
		 CASE
		 WHEN (` + title + ` LIKE ? ESCAPE '\' OR ` + original + ` LIKE ? ESCAPE '\') THEN 1 ELSE 2 END, ` +
		alias + ".popularity DESC," + alias + ".key LIMIT ?"
	args = append(args, string(kind))
	args = append(args, membershipArgs...)
	args = append(args, gateArgs...)
	needle := strings.ToLower(query)
	prefix := escapeLike(needle) + "%"
	args = append(args, needle, needle, year, year, prefix, prefix, limit)
	rows, err := c.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var keys []core.RatingKey
	for rows.Next() {
		var key core.RatingKey
		if err := rows.Scan(&key); err != nil {
			return nil, err
		}
		keys = append(keys, key)
	}
	return keys, rows.Err()
}

// Drive literal matches from the existing trigram indexes. When there is no
// usable trigram, seek the (type, lower(name), year) prefix indexes instead.
func (c *Catalog) scopedSearchTitleMatches(kind core.MediaType, query string) (string, []any) {
	d := store.DialectOf(c.db)
	if d == store.SQLite {
		if !store.IsASCII(query) && utf8.RuneCountInString(query) >= 3 {
			// FTS5 LIKE folds ASCII only. One MATCH trigram also works with
			// detail=column, and the indexed rows can check the whole term.
			needle := strings.ToLower(query)
			gram := "\"" + strings.ReplaceAll(string([]rune(needle)[:3]), "\"", "\"\"") + "\""
			return `SELECT t.key FROM catalog_titles_fts f CROSS JOIN catalog_titles t NOT INDEXED
				WHERE catalog_titles_fts MATCH ? AND t.key=f.rowid
				AND (instr(unicode_lower(t.title),?)>0 OR instr(unicode_lower(t.original_title),?)>0)
				UNION SELECT a.key FROM catalog_alt_titles_fts f CROSS JOIN catalog_alt_titles a
				WHERE catalog_alt_titles_fts MATCH ? AND a.rowid=f.rowid AND instr(unicode_lower(a.title),?)>0`,
				[]any{gram, needle, needle, gram, needle}
		}
		if sqliteTrigramMatch(query) {
			like := "%" + query + "%"
			return `SELECT rowid AS key FROM catalog_titles_fts WHERE title LIKE ?
			UNION SELECT rowid FROM catalog_titles_fts WHERE original_title LIKE ?
			UNION SELECT a.key FROM catalog_alt_titles_fts f CROSS JOIN catalog_alt_titles a
				WHERE f.title LIKE ? AND a.rowid=f.rowid`, []any{like, like, like}
		}
	}
	folded := c.pgSearchReady.Load() && !store.IsASCII(query)
	if d == store.Postgres && (folded && postgresTitleHasTrigrams(query, true) || hasSearchTrigram(query)) {
		primary, alternate, primaryArgs, alternateArgs := postgresTitlePredicates("", query, folded)
		return `SELECT key FROM catalog_titles WHERE ` + primary + `
			UNION SELECT a.key FROM catalog_alt_titles a WHERE ` + alternate, append(primaryArgs, alternateArgs...)
	}
	needle := strings.ToLower(query)
	needles := []string{needle}
	if d == store.SQLite && !store.IsASCII(query) {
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
	var parts []string
	var args []any
	for _, needle := range needles {
		upper := searchPrefixUpperBound(needle)
		for _, col := range []string{"title", "original_title"} {
			expr := "lower(" + col + ")"
			part := "SELECT key FROM catalog_titles WHERE type=? AND " + expr + ">=?"
			args = append(args, string(kind), needle)
			if upper != "" {
				part += " AND " + expr + "<?"
				args = append(args, upper)
			}
			parts = append(parts, part+` AND `+expr+` LIKE ? ESCAPE '\'`)
			args = append(args, escapeLike(needle)+"%")
		}
	}
	return strings.Join(parts, " UNION "), args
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
