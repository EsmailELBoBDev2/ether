package catalog

import (
	"strings"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

func init() {
	var ddl strings.Builder
	for _, sort := range []core.SortOrder{core.SortYear, core.SortRating, core.SortDuration, core.SortUpdated} {
		for _, desc := range []bool{false, true} {
			q := core.BrowseQuery{Filter: core.Filter{Type: core.TypeMovie}, Sort: sort, Desc: desc}
			dir := " ASC"
			if desc {
				dir = " DESC"
			}
			ddl.WriteString("CREATE INDEX " + clientSortIndex(q) + " ON catalog_titles(type,adult," + strings.TrimPrefix(sortColumn("t", sort), "t.") + dir + ",key ASC);\n")
		}
	}
	store.RegisterAfter("catalog_client_sort", "catalog")
	store.Register("catalog_client_sort", 1, ddl.String())
}

func clientSortIndex(q core.BrowseQuery) string {
	if (q.Filter.Type != core.TypeMovie && q.Filter.Type != core.TypeShow) || len(q.SecondarySorts) != 0 || len(q.SortTerms) != 0 {
		return ""
	}
	switch q.Sort {
	case core.SortYear, core.SortRating, core.SortDuration, core.SortUpdated:
		dir := "_asc"
		if q.Desc {
			dir = "_desc"
		}
		return "catalog_client_sort_" + strings.TrimPrefix(sortColumn("t", q.Sort), "t.") + dir
	default:
		return ""
	}
}
