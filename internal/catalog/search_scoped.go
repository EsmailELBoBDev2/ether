package catalog

import (
	"context"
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
	if len(supplemental) > 0 {
		keyMatch, keyArgs := c.keyMembership("key", false, supplemental)
		matches += " UNION SELECT key FROM catalog_titles WHERE " + keyMatch
		args = append(args, keyArgs...)
	}
	d := store.DialectOf(c.db)
	titleTable := "catalog_titles AS " + alias + " NOT INDEXED"
	join := " AND " + alias + ".key=m.key"
	if d == store.Postgres {
		titleTable = "LATERAL (SELECT * FROM catalog_titles WHERE key=m.key OFFSET 0) AS " + alias
		join = ""
	}
	title := "lower(" + alias + ".title)"
	original := "lower(" + alias + ".original_title)"
	q := "WITH matches(key) AS (" + matches + ") SELECT " + alias + ".key FROM matches m CROSS JOIN " + titleTable +
		" WHERE " + alias + ".type=? AND " + alias + ".adult=0 AND " + searchWithoutAlias(alias+".key") + join + " AND " + where +
		" ORDER BY CASE WHEN ?>0 AND " + alias + ".year=? THEN 0 ELSE 1 END," +
		` CASE WHEN (` + title + `=? OR ` + original + `=?) THEN 0
		 WHEN (` + title + ` LIKE ? ESCAPE '\' OR ` + original + ` LIKE ? ESCAPE '\') THEN 1 ELSE 2 END, ` +
		alias + ".popularity DESC," + alias + ".key LIMIT ?"
	args = append(args, string(kind))
	args = append(args, membershipArgs...)
	args = append(args, gateArgs...)
	needle := strings.ToLower(query)
	prefix := escapeLike(needle) + "%"
	args = append(args, year, year, needle, needle, prefix, prefix, limit)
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
	if d == store.SQLite && sqliteTrigramMatch(query) {
		like := "%" + query + "%"
		return `SELECT rowid FROM catalog_titles_fts WHERE title LIKE ?
			UNION SELECT rowid FROM catalog_titles_fts WHERE original_title LIKE ?
			UNION SELECT a.key FROM catalog_alt_titles a WHERE a.rowid IN (SELECT rowid FROM catalog_alt_titles_fts WHERE title LIKE ?)`, []any{like, like, like}
	}
	folded := c.pgSearchReady.Load() && !store.IsASCII(query)
	if d == store.Postgres && (folded && postgresTitleHasTrigrams(query, true) || hasSearchTrigram(query)) {
		primary, alternate, primaryArgs, alternateArgs := postgresTitlePredicates("", query, folded)
		return `SELECT key FROM catalog_titles WHERE ` + primary + `
			UNION SELECT a.key FROM catalog_alt_titles a WHERE ` + alternate, append(primaryArgs, alternateArgs...)
	}
	needle := strings.ToLower(query)
	r, width := utf8.DecodeLastRuneInString(needle)
	upper := needle[:len(needle)-width] + string(r+1)
	var parts []string
	var args []any
	for _, col := range []string{"title", "original_title"} {
		expr := "lower(" + col + ")"
		parts = append(parts, `SELECT key FROM catalog_titles WHERE type=? AND `+expr+`>=? AND `+expr+`<? AND `+expr+` LIKE ? ESCAPE '\'`)
		args = append(args, string(kind), needle, upper, escapeLike(needle)+"%")
	}
	return strings.Join(parts, " UNION "), args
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
