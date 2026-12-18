package pluginitems

import (
	"context"
	"database/sql"
	"strings"

	"github.com/braedonsaunders/ether/internal/store"
)

const shelfNumberCountsTable = "plugin_shelf_number_prefix_count"
const shelfNumberCountKey = "library_id,level,kind,field,prefix"
const shelfNumberKinds = "('int','float','year','rating')"
const shelfNumberShifts = "(WITH RECURSIVE shifts(n) AS (SELECT 0 UNION ALL SELECT n+4 FROM shifts WHERE n<60) SELECT n FROM shifts) sh"
const shelfNumberCountInsert = "INSERT INTO " + shelfNumberCountsTable + "(" + shelfNumberCountKey + ",cnt) "

const shelfNumberCountBackfill = shelfNumberCountInsert + `
	SELECT library_id,level,kind,field,CAST(sh.n AS TEXT)||':'||CAST(bucket >> sh.n AS TEXT),SUM(cnt)
	FROM plugin_facet_number_count CROSS JOIN ` + shelfNumberShifts + `
	WHERE kind IN ` + shelfNumberKinds + ` AND cnt<>0
	GROUP BY library_id,level,kind,field,sh.n,bucket >> sh.n;`

func init() {
	const version = 82
	store.Register("pluginitems", version, shelfNumberCountSchema(store.SQLite)+shelfNumberCountBackfill)
	store.RegisterDialect("pluginitems", version, store.Postgres, shelfNumberCountSchema(store.Postgres))
	const backfill = "plugin_shelf_projection_backfill"
	store.Register(backfill, 3, "")
	store.RegisterDeferredPostgresApply(backfill, 3, func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "LOCK TABLE plugin_facet_number_count IN SHARE MODE; DELETE FROM "+shelfNumberCountsTable+";"+shelfNumberCountBackfill)
		return err
	})
	store.RegisterLocalTable(shelfNumberCountsTable)
}

func shelfNumberCountSchema(d store.Dialect) string {
	const source = "plugin_facet_number_count"
	const ddl = `CREATE TABLE ` + shelfNumberCountsTable + ` (
		library_id BIGINT NOT NULL, level TEXT NOT NULL, kind TEXT NOT NULL, field TEXT NOT NULL,
		prefix TEXT NOT NULL, cnt BIGINT NOT NULL,
		PRIMARY KEY (` + shelfNumberCountKey + `)
	);`
	delta := func(row, value string, subtract bool) string {
		write := shelfNumberCountInsert + "SELECT " + row + ".library_id," + row + ".level," +
			row + ".kind," + row + ".field,CAST(sh.n AS TEXT)||':'||CAST(" + row + ".bucket >> sh.n AS TEXT)," +
			value + " FROM " + shelfNumberShifts + " WHERE TRUE ORDER BY sh.n" +
			" ON CONFLICT(" + shelfNumberCountKey + ") DO UPDATE SET cnt=" + shelfNumberCountsTable + ".cnt+excluded.cnt;"
		if subtract {
			write += "DELETE FROM " + shelfNumberCountsTable + " WHERE library_id=" + row + ".library_id AND level=" + row +
				".level AND kind=" + row + ".kind AND field=" + row + ".field AND cnt=0 AND prefix IN (" +
				"SELECT CAST(sh.n AS TEXT)||':'||CAST(" + row + ".bucket >> sh.n AS TEXT) FROM " + shelfNumberShifts + ");"
		}
		return write
	}
	return ddl + collectionDerivedTrigger(d, source, "INSERT", "shelf_prefix_add", "NEW.cnt<>0 AND NEW.kind IN "+shelfNumberKinds, delta("NEW", "NEW.cnt", false)) +
		collectionDerivedTrigger(d, source, "UPDATE OF cnt", "shelf_prefix_change", "NEW.cnt<>OLD.cnt AND NEW.kind IN "+shelfNumberKinds, delta("NEW", "NEW.cnt-OLD.cnt", true)) +
		collectionDerivedTrigger(d, source, "DELETE", "shelf_prefix_remove", "OLD.cnt<>0 AND OLD.kind IN "+shelfNumberKinds, delta("OLD", "-OLD.cnt", true))
}

// The range cover has at most two blocks per digit value at every depth.
// Summing those indexed prefix counts gives the exact bucket weights without
// reading the individual values or the intervening tally blocks.
func (t facetNumberTally) shelfRangeCounts(ctx context.Context, db queryer, buckets []tallyFacetBucket) error {
	var tuples []string
	var args []any
	for idx, bucket := range buckets {
		for _, seek := range shelfRangePrefixes(bucket.lo, bucket.hi, t.kind, t.field) {
			tuples = append(tuples, "(CAST(? AS INTEGER),CAST(? AS TEXT))")
			args = append(args, idx, seek.value)
		}
	}
	if len(tuples) == 0 {
		return nil
	}
	query := "WITH wanted(idx,prefix) AS (VALUES " + strings.Join(tuples, ",") + ") " +
		"SELECT w.idx,SUM(COALESCE(c.cnt,0)) FROM wanted w LEFT JOIN " + shelfNumberCountsTable +
		" c ON " + numericTallyScope + " AND c.prefix=w.prefix GROUP BY w.idx"
	rows, err := db.QueryContext(ctx, query, append(args, t.args()...)...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var idx, count int
		if err := rows.Scan(&idx, &count); err != nil {
			return err
		}
		buckets[idx].Count = count
	}
	return rows.Err()
}
