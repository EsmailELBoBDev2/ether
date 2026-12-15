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
	visibility := changed("type", "key", "adult", "browsable", "released_ts", "release_epoch",
		"show_key", "season", "episode", "content_rating", "content_rating_rank", "enforcement_rating",
		"language", "runtime_sec", "year", "collection_id", "status", "manual_type")
	ranking := changed("sort_title", "title", "popularity", "rating", "vote_count", "added_at",
		"show_added_ts", "last_air_ts", "child_count", "leaf_count")
	stmt := func(where, loss string) string {
		return "UPDATE catalog_section_hub_revision SET generation=generation+1, visibility=visibility+" + loss + " WHERE " + where + ";"
	}
	var sql strings.Builder
	sql.WriteString(schema)
	for _, event := range []struct{ action, when, where, loss string }{
		{"INSERT", "", "media=" + media("NEW"), "0"},
		{"DELETE", "", "media=" + media("OLD"), "1"},
		{"UPDATE", visibility + " OR " + ranking, "media IN (" + media("OLD") + "," + media("NEW") + ")", "CASE WHEN " + visibility + " THEN 1 ELSE 0 END"},
	} {
		name := "catalog_section_hub_" + strings.ToLower(event.action)
		when := ""
		if event.when != "" {
			when = " WHEN (" + event.when + ")"
		}
		body := stmt(event.where, event.loss)
		if !postgres {
			fmt.Fprintf(&sql, "CREATE TRIGGER %s AFTER %s ON catalog_titles%s BEGIN %s END;", name, event.action, when, body)
			continue
		}
		fmt.Fprintf(&sql, "CREATE FUNCTION %s() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN %s RETURN NULL; END; $$;", name, body)
		fmt.Fprintf(&sql, "CREATE TRIGGER %s AFTER %s ON catalog_titles FOR EACH ROW%s EXECUTE FUNCTION %s();", name, event.action, when, name)
	}
	return sql.String()
}
