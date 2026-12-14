package catalog

import (
	"strings"

	"github.com/braedonsaunders/ether/internal/store"
)

func init() {
	const component = "catalog_write_projections"
	store.RegisterAfter(component, "catalog", "catalog_season_sort")
	const now = "CAST(strftime('%s','now') AS INTEGER)"
	added, premiere := sqliteSeasonSortDates(now)
	seasonChanged := " AND (season_added_ts IS NOT " + added + " OR season_premiere_ts IS NOT " + premiere + ")"
	const seasonColumns = "type,show_key,season,released_ts,adult,release_epoch"
	store.Register(component, 1, `
DROP TRIGGER catalog_season_sort_insert;
DROP TRIGGER catalog_season_sort_delete;
DROP TRIGGER catalog_season_sort_update;
`+sqliteSeasonSortTriggers("season_added_ts="+added+",season_premiere_ts="+premiere, seasonColumns, seasonChanged)+`
DROP TRIGGER catalog_show_added_insert;
DROP TRIGGER catalog_show_added_delete;
DROP TRIGGER catalog_show_added_update;
`+guardedShowAddedTriggers(now)+`
DROP TRIGGER catalog_rank_update;
`+guardedRankUpdateTrigger())
	store.RegisterDialect(component, 1, store.Postgres, "SELECT 1;")
}

func sqliteSeasonSortDates(now string) (added, premiere string) {
	// Triggers must also run while the tier migration renames indexes. Use
	// the show/season equality as the indexable input and apply the date
	// condition in the aggregate so a global date index cannot drive it.
	const scope = " FROM catalog_titles e WHERE e.show_key=catalog_titles.show_key AND e.season=catalog_titles.season AND +e.type='episode'"
	aired := "e.release_known=1 AND e.released_ts<=" + now
	return "COALESCE((SELECT MAX(CASE WHEN " + aired + " THEN e.released_ts END)" + scope +
			"), CASE WHEN catalog_titles.release_known=1 AND catalog_titles.released_ts<=" + now + " THEN catalog_titles.released_ts END,0)",
		"COALESCE(CASE WHEN catalog_titles.release_known=1 THEN catalog_titles.released_ts END," +
			"(SELECT MIN(CASE WHEN e.adult=0 AND " + aired + " THEN e.released_ts END)" + scope + "),0)"
}

// Importing older episodes rarely changes the indexed date on their parent.
// SQLite rewrites index entries when an UPDATE assigns their columns, even
// if the computed value stayed the same.
func guardedShowAddedTriggers(now string) string {
	const oldShow = "CASE WHEN OLD.type='show' THEN OLD.key WHEN OLD.type='episode' THEN OLD.show_key END"
	const newShow = "CASE WHEN NEW.type='show' THEN NEW.key WHEN NEW.type='episode' THEN NEW.show_key END"
	date := "COALESCE((SELECT MAX(CASE WHEN e.release_known=1 AND e.released_ts<=" + now + " THEN e.released_ts END)" +
		" FROM catalog_titles e WHERE e.show_key=catalog_titles.key AND +e.type='episode'), released_ts)"
	refresh := func(where string) string {
		return "UPDATE catalog_titles SET show_added_ts=" + date + " WHERE type='show' AND " + where + " AND show_added_ts IS NOT " + date + ";"
	}
	return `
CREATE TRIGGER catalog_show_added_insert AFTER INSERT ON catalog_titles
WHEN NEW.type IN ('show','episode') BEGIN ` + refresh("key="+newShow) + ` END;
CREATE TRIGGER catalog_show_added_delete AFTER DELETE ON catalog_titles
WHEN OLD.type='episode' BEGIN ` + refresh("key=OLD.show_key") + ` END;
CREATE TRIGGER catalog_show_added_update AFTER UPDATE OF type,show_key,released_ts,release_epoch ON catalog_titles
WHEN ` + oldShow + ` IS NOT ` + newShow + ` OR OLD.type IS NOT NEW.type OR OLD.released_ts IS NOT NEW.released_ts OR OLD.release_known IS NOT NEW.release_known
BEGIN ` + refresh("key IN ("+oldShow+","+newShow+")") + ` END;
`
}

// A summary or detail UPSERT assigns each watched column. Only a changed
// projection needs to write the rank row and its covering indexes.
func guardedRankUpdateTrigger() string {
	var changed []string
	for _, column := range strings.Split(rankWatched, ",") {
		column = strings.TrimSpace(column)
		changed = append(changed, "OLD."+column+" IS NOT NEW."+column)
	}
	return `CREATE TRIGGER catalog_rank_update AFTER UPDATE OF ` + rankWatched + ` ON catalog_titles
WHEN (NEW.type IN ('movie','show') OR OLD.type IN ('movie','show')) AND (` + strings.Join(changed, " OR ") + `) BEGIN
 DELETE FROM catalog_rank_a WHERE key=OLD.key AND NEW.type NOT IN ('movie','show') AND EXISTS (SELECT 1 FROM catalog_meta WHERE k='rank_side' AND v='a');
 DELETE FROM catalog_rank_b WHERE key=OLD.key AND NEW.type NOT IN ('movie','show') AND EXISTS (SELECT 1 FROM catalog_meta WHERE k='rank_side' AND v='b');
 ` + rankUpsert("a", "NEW") + `
 ` + rankUpsert("b", "NEW") + `
 ` + rankPending("NEW") + `
END;`
}
