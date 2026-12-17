package catalog

import (
	"strings"

	"github.com/braedonsaunders/ether/internal/frontend/compactids"
	"github.com/braedonsaunders/ether/internal/store"
)

// Allocate stable Emby numbers as catalogue facts are published. Keeping the
// existing namespace preserves IDs already saved by clients.
func init() {
	const component = "emby_catalog_facet_ids"
	const kind = "facet-named"
	store.RegisterAfter(component, "catalog", "frontend_compact_ids_emby_facet")
	facets := []struct{ table, column, kind string }{
		{"catalog_genres", "genre", "genre"},
		{"catalog_studios", "studio", "studio"},
		{"catalog_keywords", "keyword", "tag"},
	}
	var refs, sqliteTriggers, postgresTriggers []string
	for _, facet := range facets {
		prefix := "'" + facet.kind + ":'||"
		refs = append(refs, "SELECT "+prefix+facet.column+" AS ref FROM "+facet.table+" WHERE "+facet.column+"<>''")
		// Facts are normally replaced by INSERT. UPDATE is also supported
		// for direct catalogue corrections.
		for _, event := range []string{"INSERT", "UPDATE OF " + facet.column} {
			name := "emby_facet_" + facet.kind + "_" + strings.ToLower(strings.Fields(event)[0])
			ref := prefix + "NEW." + facet.column
			sqliteTriggers = append(sqliteTriggers, "CREATE TRIGGER "+name+" AFTER "+event+" ON "+facet.table+
				" FOR EACH ROW WHEN NEW."+facet.column+"<>'' AND NOT EXISTS (SELECT 1 FROM frontend_compact_ids WHERE surface='emby' AND kind='facet-named' AND ref="+ref+") BEGIN\n"+
				compactids.AllocateSQL("emby", kind, "SELECT "+ref+" AS ref")+"END;\n")
			postgresTriggers = append(postgresTriggers, "CREATE TRIGGER "+name+" AFTER "+event+" ON "+facet.table+
				" FOR EACH ROW WHEN (NEW."+facet.column+"<>'') EXECUTE FUNCTION emby_catalog_allocate_facet('"+facet.kind+"','"+facet.column+"');\n")
		}
	}
	seed := compactids.SeedSQL("emby", kind, strings.Join(refs, " UNION ALL "))
	store.Register(component, 1, seed+strings.Join(sqliteTriggers, ""))
	store.RegisterDialect(component, 1, store.Postgres, seed+strings.Join(postgresTriggers, ""))
}
