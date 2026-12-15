package catalog

import (
	"fmt"
	"strings"

	"github.com/braedonsaunders/ether/internal/store"
)

func init() {
	store.Register("catalog", 95, sectionHubRevisionSQL(false))
	store.RegisterDialect("catalog", 95, store.Postgres, sectionHubRevisionSQL(true))
}

// Keep these counters in the title transaction. Summary and detail upserts,
// bulk mirrors, and direct edits all compare the values that actually landed.
func sectionHubRevisionSQL(postgres bool) string {
	const schema = `CREATE TABLE catalog_section_hub_revision (
		media TEXT PRIMARY KEY, generation BIGINT NOT NULL DEFAULT 0, visibility BIGINT NOT NULL DEFAULT 0
	);
	INSERT INTO catalog_section_hub_revision(media) VALUES ('movie'),('show');`
	// Show rows also depend on their seasons and episodes.
	media := func(row string) string {
		return "CASE WHEN " + row + ".type='movie' THEN 'movie' ELSE 'show' END"
	}
	changed := func(columns ...string) string {
		op := " IS NOT "
		if postgres {
			op = " IS DISTINCT FROM "
		}
		for i, col := range columns {
			columns[i] = "OLD." + col + op + "NEW." + col
		}
		return "(" + strings.Join(columns, " OR ") + ")"
	}
	// A change to a membership predicate may remove titles. Ranking changes
	// can use the existing response while new rows are assembled.
	visibility := changed("type", "key", "adult", "released_ts", "release_epoch",
		"show_key", "season", "episode", "content_rating", "content_rating_rank", "enforcement_rating",
		"language", "runtime_sec", "year", "collection_id", "status", "manual_type", "manual_library") +
		" OR NEW.browsable<OLD.browsable OR (OLD.type='movie' AND OLD.browsable=0 AND (NEW.popularity<OLD.popularity OR NEW.vote_count<OLD.vote_count))"
	ranking := changed("browsable", "sort_title", "title", "popularity", "rating", "vote_count", "added_at",
		"show_added_ts", "last_air_ts", "child_count", "leaf_count")
	stmt := func(where, loss string) string {
		return "UPDATE catalog_section_hub_revision SET generation=generation+1, visibility=visibility+" + loss + " WHERE " + where + ";"
	}
	var sql strings.Builder
	sql.WriteString(schema)
	trigger := func(table, action, condition, body string) {
		name := "section_hubs_" + table + "_" + strings.ToLower(action)
		when := ""
		if condition != "" {
			when = " WHEN (" + condition + ")"
		}
		if !postgres {
			fmt.Fprintf(&sql, "CREATE TRIGGER %s AFTER %s ON %s%s BEGIN %s END;", name, action, table, when, body)
			return
		}
		fmt.Fprintf(&sql, "CREATE FUNCTION %s() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN %s RETURN NULL; END; $$;", name, body)
		fmt.Fprintf(&sql, "CREATE TRIGGER %s AFTER %s ON %s FOR EACH ROW%s EXECUTE FUNCTION %s();", name, action, table, when, name)
	}
	for _, event := range []struct{ action, when, where, loss string }{
		{"INSERT", "", "media=" + media("NEW"), "0"},
		{"DELETE", "", "media=" + media("OLD"), "1"},
		{"UPDATE", visibility + " OR " + ranking, "media IN (" + media("OLD") + "," + media("NEW") + ")", "CASE WHEN " + visibility + " THEN 1 ELSE 0 END"},
	} {
		trigger("catalog_titles", event.action, event.when, stmt(event.where, event.loss))
	}
	point := func(row string) string {
		return "(SELECT " + media("t") + " FROM catalog_titles t WHERE t.key=" + row + ".key)"
	}
	// Facet and credit membership changes can remove a title from a rule
	// library or a restricted viewer's scope. Credit artwork and names do
	// not change that membership.
	for _, table := range []string{"catalog_genres", "catalog_keywords", "catalog_countries", "catalog_studios", "catalog_credits"} {
		trigger(table, "INSERT", "", stmt("media="+point("NEW"), "0"))
		trigger(table, "DELETE", "", stmt("media="+point("OLD"), "1"))
	}
	trigger("catalog_credits", "UPDATE", changed("key", "person_tmdb", "kind"),
		stmt("media IN ("+point("OLD")+","+point("NEW")+")", "1"))
	trigger("catalog_owner_includes", "INSERT", "", stmt("media="+point("NEW"), "0"))
	trigger("catalog_owner_includes", "DELETE", "", stmt("media="+point("OLD"), "1"))

	// Digital release evidence changes playability, independently of the
	// detail row. Attempts that leave the evidence unchanged are ignored.
	trigger("catalog_home_release", "INSERT", "NEW.checked=1", stmt("media='movie'", "0"))
	trigger("catalog_home_release", "UPDATE", changed("checked", "earliest_ts", "fallback_admitted"),
		stmt("media='movie'", "CASE WHEN OLD.checked=1 AND (NEW.checked=0 OR NEW.earliest_ts=0 OR NEW.earliest_ts>OLD.earliest_ts) THEN 1 ELSE 0 END"))
	trigger("catalog_home_release", "DELETE", "OLD.checked=1", stmt("media='movie'", "1"))
	return sql.String()
}
