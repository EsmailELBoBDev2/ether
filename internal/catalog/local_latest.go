package catalog

import (
	"context"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

// localLatestSource names the Local folders library whose "latest" page (a
// movie or series page newest first by date added) can walk the library's
// membership in date order (internal/localmix keeps each local membership
// row's copy of its title's type and date added). It is empty for every
// other page, and until the projection's online backfill is recorded: those
// read the library's members and sort them, as before.
func (c *Catalog) localLatestSource(ctx context.Context, q core.BrowseQuery) string {
	if q.Sort != core.SortAdded || !q.Desc || len(q.SecondarySorts) != 0 || len(q.SortTerms) != 0 || q.SortLastViewed ||
		q.AfterKey != 0 || q.ListRows != nil || (q.Filter.Type != core.TypeMovie && q.Filter.Type != core.TypeShow) ||
		q.Filter.ManualLibraryID != 0 || q.Filter.LocalFileAdded {
		return ""
	}
	source := localLibrarySource(q.Filter)
	library, ok := parseLocalLibrarySource(source)
	if !ok || source != core.LocalCatalogueSource(core.LibraryID(library)) {
		return ""
	}
	if applied, err := store.Applied(ctx, c.db, core.LocalCatalogueLatestComponent, core.LocalCatalogueLatestVersion); err != nil || !applied {
		return ""
	}
	return source
}

// browseLocalLatestPage walks one library's members of typ newest first,
// in the order of the title column the page sorts by (released_ts for a
// movie, show_added_ts for a series), and reads each candidate's title
// row for where. It stops at the page's LIMIT: the read follows the page,
// not the size of the library. notAfter, when nonzero, is a date the
// predicates already require the date added not to pass (a movie page
// that admits only released titles), so the walk starts there instead of
// reading through the library's upcoming titles first.
func (c *Catalog) browseLocalLatestPage(ctx context.Context, source string, typ core.MediaType, notAfter int64, where string, args []any, offset, limit int) ([]core.Title, error) {
	from := "libraries_catalogue_members m" + c.indexedBy("local_catalogue_latest") + " CROSS JOIN catalog_titles t ON t.key=m.key"
	if store.DialectOf(c.db) == store.Postgres {
		from = `libraries_catalogue_members m CROSS JOIN LATERAL
			(SELECT * FROM catalog_titles WHERE key=m.key OFFSET 0) t`
	}
	pageArgs := []any{source, string(typ)}
	bound := " AND m.title_added_ts IS NOT NULL"
	if notAfter != 0 {
		bound = " AND m.title_added_ts<=?"
		pageArgs = append(pageArgs, notAfter)
	}
	page := `SELECT m.key AS page_key, m.title_added_ts AS page_added FROM ` + from + `
		WHERE m.source_id=? AND m.source_id LIKE 'local:%' AND m.title_type=?` + bound + ` AND (` + where + `)
		ORDER BY m.title_added_ts DESC, m.key ASC LIMIT ? OFFSET ?`
	query := `SELECT ` + prefixedCols("result") + ` FROM (` + page + `) p
		JOIN catalog_titles result ON result.key=p.page_key ORDER BY p.page_added DESC, p.page_key ASC`
	pageArgs = append(append(pageArgs, args...), limit, offset)
	return c.queryPagedTitles(ctx, query, pageArgs...)
}
