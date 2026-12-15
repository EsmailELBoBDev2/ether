package networkindex

import "strings"

func sqliteTitleDirtyTriggers() string {
	var sql strings.Builder
	add := func(name, event, table, when, body string) {
		sql.WriteString("CREATE TRIGGER IF NOT EXISTS network_dirty_" + name + " AFTER " + event +
			" ON " + table + " WHEN " + "EXISTS (SELECT 1 FROM network_index_membership_bulk WHERE fresh=1)" + " AND (" + when + ") BEGIN " + body + " END;")
	}
	queue := func(row string) string {
		return "INSERT INTO network_index_title_dirty VALUES(" + row + ".key) ON CONFLICT DO NOTHING;"
	}
	titleFields := titleColumns + ",release_known,year,rating,popularity,language,runtime_sec,vote_count"
	changes := func(fields string) string {
		var terms []string
		for _, field := range strings.Split(fields, ",") {
			terms = append(terms, "OLD."+field+" IS NOT NEW."+field)
		}
		return strings.Join(terms, " OR ")
	}
	add("title_insert", "INSERT", "catalog_titles", "NEW.type='show'", queue("NEW"))
	add("title_delete", "DELETE", "catalog_titles", "OLD.type='show'", queue("OLD"))
	// release_known is generated, so its inputs are already in UPDATE OF.
	watched := strings.ReplaceAll(titleFields, ",release_known", "")
	add("title_update", "UPDATE OF "+watched, "catalog_titles",
		"(OLD.type='show' OR NEW.type='show') AND ("+changes(titleFields)+")", queue("OLD")+queue("NEW"))
	for _, field := range []struct{ table, column string }{
		{"catalog_studios", "studio"}, {"catalog_genres", "genre"},
		{"catalog_keywords", "keyword"}, {"catalog_countries", "country"},
	} {
		add(field.column+"_insert", "INSERT", field.table, "1=1", queue("NEW"))
		add(field.column+"_delete", "DELETE", field.table, "1=1", queue("OLD"))
		fields := "key," + field.column
		add(field.column+"_update", "UPDATE OF "+fields, field.table, changes(fields), queue("OLD")+queue("NEW"))
	}
	return sql.String()
}
