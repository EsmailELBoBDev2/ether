package pluginitems

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"math"
	"strings"

	"github.com/braedonsaunders/ether/internal/store"
	"modernc.org/sqlite"
)

// Keys preserve numeric ordering over the entire int64 and finite float64
// domains. Both engines store keys as signed integers, including for floats.
func facetFloatKey(n float64) int64 {
	if n == 0 {
		return 0
	}
	key := int64(math.Float64bits(n))
	if key < 0 {
		key ^= math.MaxInt64
	}
	return key
}

func facetKeyFloat(key int64) float64 {
	if key < 0 {
		key ^= math.MaxInt64
	}
	return math.Float64frombits(uint64(key))
}

const numericFacetMigrationVersion = 60

const numericFacetSchema = `
CREATE TABLE plugin_facet_number_member (
	library_id BIGINT NOT NULL, level TEXT NOT NULL, kind TEXT NOT NULL,
	field TEXT NOT NULL, shift INTEGER NOT NULL, bucket BIGINT NOT NULL, item_ref TEXT NOT NULL,
	released BIGINT NOT NULL, added_at BIGINT NOT NULL, year BIGINT NOT NULL, search_label TEXT NOT NULL,
	PRIMARY KEY (item_ref, kind, field, shift, bucket)
);
CREATE INDEX plugin_facet_number_newest ON plugin_facet_number_member
	(library_id, level, kind, field, shift, bucket, released DESC, added_at DESC, year DESC, item_ref);
CREATE INDEX plugin_facet_number_probe ON plugin_facet_number_member
	(library_id, level, kind, field, shift, released DESC, added_at DESC, year DESC, item_ref);
CREATE TABLE plugin_facet_number_count (
	library_id BIGINT NOT NULL, level TEXT NOT NULL, kind TEXT NOT NULL,
	field TEXT NOT NULL, shift INTEGER NOT NULL, bucket BIGINT NOT NULL, cnt BIGINT NOT NULL, search_label TEXT NOT NULL,
	PRIMARY KEY (library_id, level, kind, field, shift, bucket)
);
CREATE INDEX plugin_facet_number_by_count ON plugin_facet_number_count
	(library_id, level, kind, field, shift, cnt DESC, bucket) WHERE cnt > 0;
CREATE INDEX plugin_facet_number_empty ON plugin_facet_number_count
	(library_id, level, kind, field) WHERE cnt=0;
-- sort_count = -1 ranks keys by value, 0 ranks counts, and a positive
-- sort_count ranks the keys that share that count.
CREATE TABLE plugin_facet_number_rank (
	library_id BIGINT NOT NULL, level TEXT NOT NULL, kind TEXT NOT NULL,
	field TEXT NOT NULL, search_key TEXT NOT NULL, sort_count BIGINT NOT NULL, shift INTEGER NOT NULL,
	bucket BIGINT NOT NULL, n BIGINT NOT NULL,
	PRIMARY KEY (library_id, level, kind, field, search_key, sort_count, shift, bucket)
);
CREATE INDEX plugin_facet_number_rank_empty ON plugin_facet_number_rank
	(library_id, level, kind, field, search_key, sort_count) WHERE n=0;
CREATE TABLE plugin_facet_number_search (
	library_id BIGINT NOT NULL, level TEXT NOT NULL, kind TEXT NOT NULL, field TEXT NOT NULL,
	search_key TEXT NOT NULL, bucket BIGINT NOT NULL, cnt BIGINT NOT NULL,
	PRIMARY KEY (library_id, level, kind, field, search_key, bucket)
);
CREATE INDEX plugin_facet_number_search_count ON plugin_facet_number_search
	(library_id, level, kind, field, search_key, cnt DESC, bucket);
CREATE INDEX plugin_facet_number_search_bucket ON plugin_facet_number_search
	(library_id, level, kind, field, bucket);
CREATE TABLE plugin_facet_number_prefix (width INTEGER PRIMARY KEY);
INSERT INTO plugin_facet_number_prefix
WITH RECURSIVE lengths(width) AS (
	SELECT 1 UNION ALL SELECT width+1 FROM lengths WHERE width<340
) SELECT width FROM lengths;
CREATE TABLE plugin_facet_number_shift (shift INTEGER PRIMARY KEY);
INSERT INTO plugin_facet_number_shift VALUES
	(0),(4),(8),(12),(16),(20),(24),(28),(32),(36),(40),(44),(48),(52),(56),(60);
`

const numericFacetMemberInsert = `INSERT INTO plugin_facet_number_member
	(library_id, level, kind, field, shift, bucket, item_ref, released, added_at, year, search_label)
	SELECT DISTINCT library_id, level, kind, field, shift, bucket >> shift, item_ref, released, added_at, year, search_label
	FROM plugin_facet_number_source CROSS JOIN plugin_facet_number_shift`

const numericFacetMemberShifts = "(shift=0 OR kind IN ('year','rating'))"

const numericFacetMemberBackfill = numericFacetMemberInsert + " WHERE " + numericFacetMemberShifts

const numericFacetCountInsert = `INSERT INTO plugin_facet_number_count
	(library_id, level, kind, field, shift, bucket, cnt, search_label)`

const numericFacetRankInsert = `INSERT INTO plugin_facet_number_rank
	(library_id, level, kind, field, search_key, sort_count, shift, bucket, n)`

const numericFacetSearchInsert = `INSERT INTO plugin_facet_number_search
	(library_id, level, kind, field, search_key, bucket, cnt)`

func facetSourceView(pg bool) string {
	floatKey := func(expr string) string { return "ether_facet_float_key(" + expr + ")" }
	dateYear := func(expr string) string {
		if pg {
			return "CAST(EXTRACT(YEAR FROM to_timestamp(" + expr + ") AT TIME ZONE 'UTC') AS BIGINT)"
		}
		return "CAST(strftime('%Y', " + expr + ", 'unixepoch') AS BIGINT)"
	}
	validDate := func(expr string) string {
		return expr + " BETWEEN -30610224000 AND 253402300799 AND " + expr + " <> 0"
	}
	item := func(kind, value, predicate string) string {
		level, label := "level", "''"
		if strings.HasPrefix(kind, "all-") {
			level = "''"
		}
		if kind == "rating" || kind == "all-rating" {
			// The exact-value API has historically used the database's
			// spelling. Range labels use the canonical Go formatter.
			label = "CAST(rating AS TEXT)"
		}
		return "SELECT library_id, " + level + " AS level, '" + kind + "' AS kind, '' AS field, " + value +
			" AS bucket, item_ref, released, added_at, year, " + label + " AS search_label FROM plugin_items WHERE " + predicate
	}
	field := func(kind, value, predicate string) string {
		label := "''"
		switch kind {
		case "int":
			label = "CAST(f.v_int AS TEXT)"
		case "float":
			label = "ether_facet_float_label(f.v_real)"
		}
		return "SELECT i.library_id, i.level, '" + kind + "', f.field, " + value +
			", f.item_ref, i.released, i.added_at, i.year, " + label + " FROM plugin_item_fields f" +
			" JOIN plugin_items i ON i.item_ref=f.item_ref WHERE f.v_text='' AND (" + predicate + ")"
	}
	return "CREATE VIEW plugin_facet_number_source AS\n" + strings.Join([]string{
		item("year", "year", "year > 0"),
		item("all-year", "year", "year > 0"),
		item("all-rating", floatKey("rating"), "rating > 0"),
		item("release-second", "released", "released <> 0"),
		item("all-release-second", "released", "released <> 0"),
		item("decade", "(year / 10) * 10", "year BETWEEN 1000 AND 9999"),
		item("rating", floatKey("rating"), "rating > 0"),
		item("released", dateYear("released"), validDate("released")),
		field("int", "f.v_int", "f.v_real = 0"),
		field("float", floatKey("f.v_real"), "f.v_int = 0"),
		field("date", dateYear("f.v_int"), validDate("f.v_int")),
		field("date-decade", "("+dateYear("f.v_int")+" / 10) * 10", validDate("f.v_int")),
		field("duration", "CASE WHEN f.v_int < 600 THEN 0 WHEN f.v_int < 1800 THEN 1 WHEN f.v_int < 3600 THEN 2 WHEN f.v_int < 7200 THEN 3 ELSE 4 END", "f.v_int >= 0 AND f.v_real = 0"),
	}, "\nUNION ALL\n") + ";\n"
}

const numericFacetRangeKinds = "('int','float')"

const numericFacetRangeLeaves = "shift=0 AND kind IN " + numericFacetRangeKinds

// Build the same aggregates as the row triggers, one table at a time, before
// installing those triggers in the migration transaction.
func numericFacetBackfill(pg bool) string {
	return numericFacetMemberBackfill + `;

-- Year and rating members already include their shifted buckets. Calendar
-- and other exact-only members contribute only to their stored bucket.
` + numericFacetCountInsert + `
SELECT library_id, level, kind, field, shift, bucket, COUNT(*),
	CASE WHEN shift=0 THEN MIN(search_label) ELSE '' END
FROM plugin_facet_number_member
GROUP BY library_id, level, kind, field, shift, bucket;

-- Numeric collection fields store only exact members. Roll up their counts
-- once per exact value to populate the higher shifts.
` + numericFacetCountInsert + `
SELECT c.library_id, c.level, c.kind, c.field, s.shift, c.bucket >> s.shift AS count_bucket, SUM(c.cnt), ''
FROM plugin_facet_number_count c CROSS JOIN plugin_facet_number_shift s
WHERE c.shift=0 AND c.kind IN ` + numericFacetRangeKinds + ` AND s.shift>0
GROUP BY c.library_id, c.level, c.kind, c.field, s.shift, count_bucket;
` + numericFacetSearchBackfill(pg) + `

-- The empty search key ranks all exact values. Each other key ranks the
-- exact values in its search postings, with the same three sort modes.
` + numericFacetRankInsert + `
WITH rank_modes(mode) AS (VALUES (-1), (0), (1)), postings AS (
	SELECT library_id, level, kind, field, '' AS search_key, bucket, cnt
	FROM plugin_facet_number_count WHERE ` + numericFacetRangeLeaves + `
	UNION ALL
	SELECT library_id, level, kind, field, search_key, bucket, cnt
	FROM plugin_facet_number_search
)
SELECT p.library_id, p.level, p.kind, p.field, p.search_key,
	CASE WHEN r.mode=1 THEN p.cnt ELSE r.mode END AS sort_count, s.shift,
	(CASE WHEN r.mode=0 THEN p.cnt ELSE p.bucket END) >> s.shift AS rank_bucket,
	COUNT(*)
FROM postings p CROSS JOIN plugin_facet_number_shift s CROSS JOIN rank_modes r
WHERE s.shift>0 OR r.mode=0
GROUP BY p.library_id, p.level, p.kind, p.field, p.search_key, sort_count, s.shift, rank_bucket;
`
}

func numericFacetSearchBackfill(pg bool) string {
	if pg {
		return numericFacetSearchInsert + `
SELECT c.library_id, c.level, c.kind, c.field, k.search_key, c.bucket, c.cnt
FROM plugin_facet_number_count c
CROSS JOIN LATERAL (` + numericSearchKeyCTEs(true, "SELECT ltrim(c.search_label, '-')") + `
	SELECT search_key FROM keys
) k
WHERE ` + numericFacetRangeLeaves + `;
`
	}
	// Compute keys once per normalized label and join them back to all
	// matching values, including positive and negative values of equal magnitude.
	return numericFacetSearchInsert + numericSearchKeyCTEs(false, `
	SELECT DISTINCT ltrim(search_label, '-') FROM plugin_facet_number_count WHERE `+numericFacetRangeLeaves) + `
SELECT c.library_id, c.level, c.kind, c.field, k.search_key, c.bucket, c.cnt
FROM plugin_facet_number_count c CROSS JOIN keys k
WHERE ` + numericFacetRangeLeaves + ` AND k.value=ltrim(c.search_label, '-');
`
}

func refillNumericFacets(ctx context.Context, tx *sql.Tx) error {
	for _, stmt := range []string{
		"DELETE FROM plugin_facet_number_member",
		"DELETE FROM plugin_facet_number_count",
		"DELETE FROM plugin_facet_number_search",
		"DELETE FROM plugin_facet_number_rank",
		numericFacetMemberBackfill,
	} {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("rebuild numeric facets: %w", err)
		}
	}
	return nil
}

func numericFacetDelta(ref string, delta int) string {
	cols := ref + ".library_id, " + ref + ".level, " + ref + ".kind, " + ref + ".field"
	stmt := numericFacetCountInsert + fmt.Sprintf(`
SELECT %s, s.shift, %s.bucket >> CASE WHEN %s.kind IN %s THEN s.shift ELSE 0 END, %d, CASE WHEN s.shift=0 THEN %s.search_label ELSE '' END FROM plugin_facet_number_shift s
WHERE s.shift=%s.shift OR %s.kind IN %s
ORDER BY s.shift
ON CONFLICT(library_id,level,kind,field,shift,bucket) DO UPDATE
SET cnt=plugin_facet_number_count.cnt+excluded.cnt;
`, cols, ref, ref, numericFacetRangeKinds, delta, ref, ref, ref, numericFacetRangeKinds)
	if delta < 0 {
		stmt += "DELETE FROM plugin_facet_number_count WHERE (library_id,level,kind,field)=(" + cols + ")" +
			" AND cnt=0 AND (shift=" + ref + ".shift OR " + ref + ".kind IN " + numericFacetRangeKinds + ")" +
			" AND bucket=(" + ref + ".bucket >> CASE WHEN " + ref + ".kind IN " + numericFacetRangeKinds + " THEN shift ELSE 0 END);"
	}
	return stmt
}

// Only declared numeric collection fields use this rank index. Calendar
// values have a fixed domain, and envelope collections display ranges.
func numericFacetRankDelta(ref, searchKey string, add bool, threshold, filter string) string {
	columns := ref + ".library_id," + ref + ".level," + ref + ".kind," + ref + ".field"
	op := "+1"
	if !add {
		op = "-1"
	}
	return numericFacetRankInsert + fmt.Sprintf(`
SELECT %s, %s, rank_mode.sort_count, s.shift,
	(CASE WHEN rank_mode.sort_count=0 THEN %s.cnt ELSE %s.bucket END) >> s.shift, %s
FROM plugin_facet_number_shift s CROSS JOIN (
	SELECT CAST(-1 AS BIGINT) AS sort_count WHERE %s
	UNION ALL SELECT 0
	UNION ALL SELECT %s.cnt
) rank_mode
WHERE (%s) AND (s.shift>0 OR rank_mode.sort_count=0)
ORDER BY rank_mode.sort_count,s.shift
ON CONFLICT(library_id,level,kind,field,search_key,sort_count,shift,bucket) DO UPDATE
SET n=plugin_facet_number_rank.n+excluded.n;
`, columns, searchKey, ref, ref, op, threshold, ref, filter)
}

// Each numeric label has at most two searchable words. Store the keys
// for either word prefix or for two independent prefixes, keeping one
// posting when both words satisfy the same search.
func numericSearchKeyCTEs(pg bool, labels string) string {
	position := "instr"
	if pg {
		position = "strpos"
	}
	return `
WITH labels(value) AS (` + labels + `),
words(value,a,b) AS (
	SELECT value, CASE WHEN ` + position + `(value,'.')=0 THEN value
		ELSE substr(value,1,` + position + `(value,'.')-1) END,
		CASE WHEN ` + position + `(value,'.')=0 THEN ''
		ELSE substr(value,` + position + `(value,'.')+1) END
	FROM labels
),
left_prefix(value,token) AS (
	SELECT value, substr(a,1,width) FROM words CROSS JOIN plugin_facet_number_prefix WHERE width<=length(a)
),
right_prefix(value,token) AS (
	SELECT value, substr(b,1,width) FROM words CROSS JOIN plugin_facet_number_prefix WHERE width<=length(b)
),
keys(value,search_key) AS (
	SELECT value, token FROM left_prefix
	UNION SELECT value, token FROM right_prefix
	UNION SELECT l.value, CASE WHEN l.token<r.token THEN l.token || ':' || r.token ELSE r.token || ':' || l.token END
	FROM left_prefix l JOIN right_prefix r ON r.value=l.value
	WHERE substr(l.token,1,length(r.token))<>r.token AND substr(r.token,1,length(l.token))<>l.token
)
`
}

func numericSearchInsert(pg bool) string {
	return numericFacetSearchInsert + numericSearchKeyCTEs(pg, "SELECT ltrim(NEW.search_label, '-')") + `
SELECT NEW.library_id,NEW.level,NEW.kind,NEW.field,search_key,NEW.bucket,NEW.cnt FROM keys ORDER BY search_key;
`
}

func numericFacetSource(pg bool) string {
	var ddl strings.Builder
	if pg {
		// Normalize minus zero before extracting the IEEE 754 bits.
		ddl.WriteString(`CREATE FUNCTION ether_facet_float_key(n double precision) RETURNS bigint
LANGUAGE SQL IMMUTABLE STRICT AS $$
	SELECT CASE WHEN n = 0 THEN 0 WHEN n < 0 THEN bits # 9223372036854775807 ELSE bits END
	FROM (SELECT ('x' || encode(float8send(n), 'hex'))::bit(64)::bigint AS bits) f
$$;
`)
		ddl.WriteString(`CREATE FUNCTION ether_facet_float_label(n double precision) RETURNS text
LANGUAGE SQL IMMUTABLE STRICT SET extra_float_digits=3 AS $$
	SELECT CASE WHEN n=0 THEN '0' WHEN strpos(decimal,'.')=0 THEN decimal
		ELSE rtrim(rtrim(decimal, '0'),'.') END
	FROM (SELECT CAST(CAST(CAST(n AS TEXT) AS NUMERIC) AS TEXT) AS decimal) f
$$;
`)
	}
	ddl.WriteString(facetSourceView(pg))
	return ddl.String()
}

func numericFacetTriggers(pg bool) string {
	var ddl strings.Builder
	add := func(name, table, op, condition, body string) {
		if pg {
			fmt.Fprintf(&ddl, `CREATE FUNCTION %s() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN %s RETURN NULL; END; $$;
CREATE TRIGGER %s AFTER %s ON %s FOR EACH ROW %s EXECUTE FUNCTION %s();
`, name, body, name, op, table, condition, name)
		} else {
			fmt.Fprintf(&ddl, "CREATE TRIGGER %s AFTER %s ON %s %s BEGIN %s END;\n", name, op, table, condition, body)
		}
	}
	add("plugin_facet_number_add", "plugin_facet_number_member", "INSERT", "", numericFacetDelta("NEW", 1))
	add("plugin_facet_number_subtract", "plugin_facet_number_member", "DELETE", "", numericFacetDelta("OLD", -1))

	when := func(condition string) string {
		if pg {
			return "WHEN (" + condition + ")"
		}
		return "WHEN " + condition
	}
	removeEmptyRanks := func(searchKey string) string {
		return "DELETE FROM plugin_facet_number_rank WHERE library_id=NEW.library_id AND level=NEW.level AND kind=NEW.kind AND field=NEW.field AND search_key=" + searchKey + " AND sort_count IN (-1,0,OLD.cnt) AND n=0;"
	}
	leaf := "NEW.shift=0 AND NEW.kind IN " + numericFacetRangeKinds
	add("plugin_facet_number_rank_add", "plugin_facet_number_count", "INSERT",
		when(leaf+" AND NEW.cnt>0"), numericFacetRankDelta("NEW", "''", true, "1=1", "1=1")+numericSearchInsert(pg))
	const searchBucket = "library_id=NEW.library_id AND level=NEW.level AND kind=NEW.kind AND field=NEW.field AND bucket=NEW.bucket"
	add("plugin_facet_number_rank_change", "plugin_facet_number_count", "UPDATE OF cnt",
		when(leaf+" AND NEW.cnt<>OLD.cnt"),
		numericFacetRankDelta("OLD", "''", false, "NEW.cnt=0", "1=1")+
			numericFacetRankDelta("NEW", "''", true, "OLD.cnt=0", "NEW.cnt>0")+
			removeEmptyRanks("''")+
			"UPDATE plugin_facet_number_search SET cnt=NEW.cnt WHERE "+searchBucket+";"+
			"DELETE FROM plugin_facet_number_search WHERE "+searchBucket+" AND cnt=0;")
	add("plugin_facet_number_search_add", "plugin_facet_number_search", "INSERT", "",
		numericFacetRankDelta("NEW", "NEW.search_key", true, "1=1", "1=1"))
	add("plugin_facet_number_search_change", "plugin_facet_number_search", "UPDATE OF cnt", when("NEW.cnt<>OLD.cnt"),
		numericFacetRankDelta("OLD", "OLD.search_key", false, "NEW.cnt=0", "1=1")+
			numericFacetRankDelta("NEW", "NEW.search_key", true, "OLD.cnt=0", "NEW.cnt>0")+removeEmptyRanks("NEW.search_key"))

	const item = "plugin_items"
	const fields = "plugin_item_fields"
	remove := "DELETE FROM plugin_facet_number_member WHERE item_ref=OLD.item_ref"
	insert := numericFacetMemberInsert + " WHERE " + numericFacetMemberShifts + " AND item_ref=NEW.item_ref"
	add("plugin_facet_number_item_insert", item, "INSERT", "", insert+";")
	add("plugin_facet_number_item_delete", item, "DELETE", "", remove+";")

	cols := []string{"library_id", "level", "released", "added_at", "year", "rating"}
	compare := make([]string, 0, len(cols))
	for _, col := range cols {
		compare = append(compare, "OLD."+col+"<>NEW."+col)
	}
	add("plugin_facet_number_item_update", item, "UPDATE OF "+strings.Join(cols, ","),
		when(strings.Join(compare, " OR ")), remove+";"+insert+";")

	remove += " AND field=OLD.field AND kind IN ('int','float','date','date-decade','duration');"
	insert += " AND field=NEW.field AND kind IN ('int','float','date','date-decade','duration');"
	// Replace one item's field at a time. This also handles indexed-field
	// rebuilds, which may rewrite fields without updating the item envelope.
	add("plugin_facet_number_field_insert", fields, "INSERT", when("NEW.v_text=''"), strings.ReplaceAll(remove, "OLD.", "NEW.")+insert)
	add("plugin_facet_number_field_delete", fields, "DELETE", when("OLD.v_text=''"), remove+strings.ReplaceAll(insert, "NEW.", "OLD."))
	add("plugin_facet_number_field_update", fields, "UPDATE OF item_ref,field,v_text,v_int,v_real",
		when("OLD.v_text='' OR NEW.v_text=''"), remove+strings.ReplaceAll(insert, "NEW.", "OLD.")+strings.ReplaceAll(remove, "OLD.", "NEW.")+insert)
	return ddl.String()
}

func init() {
	sqlite.MustRegisterDeterministicScalarFunction("ether_facet_float_key", 1,
		func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
			switch n := args[0].(type) {
			case float64:
				return facetFloatKey(n), nil
			case int64:
				return facetFloatKey(float64(n)), nil
			default:
				return nil, fmt.Errorf("unexpected facet number type %T", n)
			}
		})
	sqlite.MustRegisterDeterministicScalarFunction("ether_facet_float_label", 1,
		func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
			switch n := args[0].(type) {
			case float64:
				if n == 0 {
					return "0", nil
				}
				return numericFacetLabel(n), nil
			case int64:
				return numericFacetLabel(n), nil
			default:
				return nil, fmt.Errorf("unexpected facet number type %T", n)
			}
		})

	store.Register("pluginitems", numericFacetMigrationVersion, numericFacetSchema+numericFacetSource(false)+numericFacetBackfill(false)+numericFacetTriggers(false))
	pgSchema := strings.Replace(numericFacetSchema, "item_ref TEXT NOT NULL", `item_ref TEXT COLLATE "C" NOT NULL`, 1)
	// Acquire the same write locks as CREATE TRIGGER before reading the source
	// tables so writes cannot slip in between backfill and trigger installation.
	const pgLock = "LOCK TABLE plugin_items, plugin_item_fields IN SHARE ROW EXCLUSIVE MODE;\n"
	store.RegisterDialect("pluginitems", numericFacetMigrationVersion, store.Postgres, pgSchema+numericFacetSource(true)+pgLock+numericFacetBackfill(true)+numericFacetTriggers(true))
	store.RegisterLocalTable("plugin_facet_number_member")
	store.RegisterLocalTable("plugin_facet_number_count")
	store.RegisterLocalTable("plugin_facet_number_shift")
	store.RegisterLocalTable("plugin_facet_number_rank")
	store.RegisterLocalTable("plugin_facet_number_search")
	store.RegisterLocalTable("plugin_facet_number_prefix")
	store.RegisterRestore("plugin_facet_numbers", func(context.Context, *sql.Tx) (func(context.Context, *sql.Tx) error, error) {
		return refillNumericFacets, nil
	}, "plugin_facet_number_member", "plugin_facet_number_count", "plugin_facet_number_shift", "plugin_facet_number_rank", "plugin_facet_number_search", "plugin_facet_number_prefix")
}
