package app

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
	store.RegisterAfter(component, "catalog", "frontend_compact_ids")
	facets := []struct{ table, column, kind string }{
		{"catalog_genres", "genre", "genre"},
		{"catalog_studios", "studio", "studio"},
		{"catalog_keywords", "keyword", "tag"},
	}
	var refs, sqliteTriggers, postgresTriggers []string
	postgres := `
CREATE FUNCTION emby_catalog_allocate_facet() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE reference TEXT; allocated BIGINT;
BEGIN
 reference := TG_ARGV[0] || ':' || (to_jsonb(NEW)->>TG_ARGV[1]);
 IF EXISTS (SELECT 1 FROM frontend_compact_ids
  WHERE surface='emby' AND kind='facet-named' AND ref=reference) THEN RETURN NULL; END IF;
 UPDATE frontend_compact_id_counters SET last_id=last_id WHERE surface='emby' AND kind='facet-named';
 IF NOT EXISTS (SELECT 1 FROM frontend_compact_ids
  WHERE surface='emby' AND kind='facet-named' AND ref=reference) THEN
  UPDATE frontend_compact_id_counters SET last_id=last_id+1
  WHERE surface='emby' AND kind='facet-named' AND last_id<2147483647 RETURNING last_id INTO allocated;
  IF NOT FOUND THEN RAISE EXCEPTION 'Emby facet identity namespace exhausted'; END IF;
  INSERT INTO frontend_compact_ids(surface,kind,ref,id) VALUES('emby','facet-named',reference,allocated);
 END IF;
 RETURN NULL;
END $$;
`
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
	store.RegisterDialect(component, 1, store.Postgres, seed+postgres+strings.Join(postgresTriggers, ""))
}

func init() {
	const component = "emby_plugin_facet_ids"
	store.RegisterAfter(component, "pluginitems", "emby_catalog_facet_ids")
	var seedRefs, sqliteTriggers, postgresTriggers []string
	for _, facet := range []struct{ kind, fields string }{
		{"genre", "('genre','genres','tag','tags')"},
		{"musicgenre", "('genre','genres','tag','tags')"},
		{"studio", "('studio','studios')"},
		{"tag", "('tag','tags')"},
	} {
		prefix := "'" + facet.kind + ":'||"
		seedRefs = append(seedRefs, "SELECT "+prefix+"v_text AS ref FROM plugin_item_field_tally WHERE cnt>0 AND v_text<>'' AND field IN "+facet.fields)
		ref := prefix + "NEW.v_text"
		when := "NEW.cnt>0 AND NEW.v_text<>'' AND NEW.field IN " + facet.fields
		name := "emby_plugin_facet_" + facet.kind
		// The tally receives new vocabulary through inserts (including
		// UPSERT). Previously allocated IDs survive deletes and rebuilds.
		sqliteTriggers = append(sqliteTriggers, "CREATE TRIGGER "+name+" AFTER INSERT ON plugin_item_field_tally"+
			" FOR EACH ROW WHEN "+when+" AND NOT EXISTS (SELECT 1 FROM frontend_compact_ids"+
			" WHERE surface='emby' AND kind='facet-named' AND ref="+ref+") BEGIN\n"+
			compactids.AllocateSQL("emby", "facet-named", "SELECT "+ref+" AS ref")+"END;\n")
		postgresTriggers = append(postgresTriggers, "CREATE TRIGGER "+name+" AFTER INSERT ON plugin_item_field_tally"+
			" FOR EACH ROW WHEN ("+when+") EXECUTE FUNCTION emby_catalog_allocate_facet('"+facet.kind+"','v_text');\n")
	}
	seed := compactids.SeedSQL("emby", "facet-named", strings.Join(seedRefs, " UNION ALL "))
	store.Register(component, 1, seed+strings.Join(sqliteTriggers, ""))
	store.RegisterDialect(component, 1, store.Postgres, seed+strings.Join(postgresTriggers, ""))
}
