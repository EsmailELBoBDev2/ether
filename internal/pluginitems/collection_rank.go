package pluginitems

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"math"
	"strings"

	"github.com/braedonsaunders/ether/internal/store"
	"modernc.org/sqlite"
)

const collectionRankBucketSize = 128
const collectionRankGroup = "collection_id,library_id,scope,ordering"
const collectionRankGroupWhere = "collection_id=? AND library_id=? AND scope=? AND ordering=?"

func init() {
	sqlite.MustRegisterDeterministicScalarFunction("collection_rank_integer", 1, func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
		n, _ := args[0].(int64)
		return fmt.Sprintf("%016x", uint64(n)^(1<<63)), nil
	})
	sqlite.MustRegisterDeterministicScalarFunction("collection_rank_float", 1, func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
		var v float64
		switch n := args[0].(type) {
		case int64:
			v = float64(n)
		case float64:
			v = n
		}
		if v == 0 {
			v = 0
		}
		bits := math.Float64bits(v)
		if bits>>63 != 0 {
			bits = ^bits
		} else {
			bits ^= 1 << 63
		}
		return fmt.Sprintf("%016x", bits), nil
	})
	store.Register("pluginitems", 47, "SELECT 1;")
	for _, dialect := range []store.Dialect{store.SQLite, store.Postgres} {
		apply := func(ctx context.Context, tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, collectionRankSchema(dialect)); err != nil {
				return err
			}
			return seedCollectionRanks(ctx, tx, dialect)
		}
		if dialect == store.SQLite {
			store.RegisterSQLiteApply("pluginitems", 47, apply)
		} else {
			store.RegisterPostgresApply("pluginitems", 47, apply)
		}
	}
	store.RegisterLocalTable("plugin_collection_rank_rows")
	store.RegisterLocalTable("plugin_collection_rank_buckets")
	store.RegisterLocalTable("plugin_collection_rank_builds")
	store.RegisterRestore("plugin_collection_rank", func(context.Context, *sql.Tx) (func(context.Context, *sql.Tx) error, error) {
		return func(ctx context.Context, tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, `DELETE FROM plugin_collection_rank_rows; DELETE FROM plugin_collection_rank_buckets;`); err != nil {
				return err
			}
			return seedCollectionRanks(ctx, tx, store.RestoreDialect(ctx))
		}, nil
	}, "plugin_collection_rank_rows", "plugin_collection_rank_buckets")
}

func collectionRankMatch(table, row string) string {
	var cols []string
	for _, c := range strings.Split(collectionRankGroup, ",") {
		cols = append(cols, table+"."+c+"="+row+"."+c)
	}
	return strings.Join(cols, " AND ")
}

func collectionRankSchema(dialect store.Dialect) string {
	collation := "BINARY"
	var fn string
	if dialect == store.Postgres {
		collation = `"C"`
		fn = `CREATE OR REPLACE FUNCTION collection_rank_integer(n bigint) RETURNS text LANGUAGE sql IMMUTABLE AS
 $$ SELECT lpad(to_hex(n # '-9223372036854775808'::bigint),16,'0') $$;
 CREATE OR REPLACE FUNCTION collection_rank_float(n double precision) RETURNS text LANGUAGE sql IMMUTABLE AS
 $$ SELECT lpad(to_hex(CASE WHEN bits<0 THEN ~bits ELSE bits # '-9223372036854775808'::bigint END),16,'0')
 FROM (SELECT ('x'||encode(float8send(CASE WHEN n=0 THEN 0::double precision ELSE n END),'hex'))::bit(64)::bigint bits) b $$;`
	}
	ddl := fn + fmt.Sprintf(`
CREATE TABLE IF NOT EXISTS plugin_collection_rank_rows(
 collection_id BIGINT NOT NULL, library_id BIGINT NOT NULL, scope TEXT NOT NULL, ordering TEXT NOT NULL,
 sort_key TEXT COLLATE %[1]s NOT NULL,item_ref TEXT NOT NULL,v_text TEXT NOT NULL,v_int BIGINT NOT NULL,v_real DOUBLE PRECISION NOT NULL,
 PRIMARY KEY(collection_id,library_id,scope,ordering,sort_key)
);
CREATE INDEX IF NOT EXISTS plugin_collection_rank_member ON plugin_collection_rank_rows(collection_id,item_ref,ordering);
CREATE TABLE IF NOT EXISTS plugin_collection_rank_buckets(
 collection_id BIGINT NOT NULL, library_id BIGINT NOT NULL, scope TEXT NOT NULL, ordering TEXT NOT NULL,
 prefix TEXT COLLATE %[1]s NOT NULL,parent TEXT COLLATE %[1]s NOT NULL,total BIGINT NOT NULL,split INTEGER NOT NULL,
 PRIMARY KEY(collection_id,library_id,scope,ordering,prefix)
);
CREATE INDEX IF NOT EXISTS plugin_collection_rank_children ON plugin_collection_rank_buckets(collection_id,library_id,scope,ordering,parent,prefix);
CREATE INDEX IF NOT EXISTS plugin_collection_rank_empty ON plugin_collection_rank_buckets(collection_id,library_id,scope,ordering) WHERE total=0;
CREATE TABLE IF NOT EXISTS plugin_collection_rank_builds(collection_id BIGINT PRIMARY KEY);
`, collation)
	lock := func(row string) string {
		if dialect != store.Postgres {
			return ""
		}
		return fmt.Sprintf(`INSERT INTO plugin_collection_rank_buckets VALUES (%[1]s.collection_id,%[1]s.library_id,%[1]s.scope,%[1]s.ordering,'','~',0,0)
 ON CONFLICT DO NOTHING;
 UPDATE plugin_collection_rank_buckets SET total=total WHERE %[2]s AND prefix='';`, row, collectionRankMatch("plugin_collection_rank_buckets", row))
	}
	path := func(row string) string {
		return fmt.Sprintf(`WITH RECURSIVE path(prefix,parent) AS (
 SELECT CAST('' AS TEXT),CAST('~' AS TEXT)
 UNION ALL SELECT substr(%[1]s.sort_key,1,length(path.prefix)+1),path.prefix
 FROM path JOIN plugin_collection_rank_buckets b ON %[2]s AND b.prefix=path.prefix AND b.split=1)`, row, collectionRankMatch("b", row))
	}
	add := lock("NEW") + `INSERT INTO plugin_collection_rank_buckets ` + path("NEW") + `
 SELECT NEW.collection_id,NEW.library_id,NEW.scope,NEW.ordering,prefix,parent,1,0 FROM path WHERE TRUE
 ON CONFLICT(` + collectionRankGroup + `,prefix) DO UPDATE SET total=plugin_collection_rank_buckets.total+1;`
	remove := lock("OLD") + `UPDATE plugin_collection_rank_buckets SET total=total-1 WHERE ` + collectionRankMatch("plugin_collection_rank_buckets", "OLD") + `
 AND prefix IN (` + path("OLD") + ` SELECT prefix FROM path);
 DELETE FROM plugin_collection_rank_buckets WHERE ` + collectionRankMatch("plugin_collection_rank_buckets", "OLD") + ` AND total=0;`
	split := fmt.Sprintf(`INSERT INTO plugin_collection_rank_buckets
 WITH RECURSIVE keys AS MATERIALIZED (
  SELECT r.sort_key FROM plugin_collection_rank_rows r WHERE %[1]s AND r.sort_key>=NEW.prefix AND r.sort_key<NEW.prefix||'~'
 ), ends AS (
  SELECT MIN(sort_key) first,MAX(sort_key) last FROM keys
 ), shared(depth) AS (
  SELECT length(NEW.prefix) UNION ALL SELECT depth+1 FROM shared CROSS JOIN ends
  WHERE substr(first,depth+1,1)=substr(last,depth+1,1) AND depth<length(first)
 ), split_at AS (SELECT MAX(depth) depth FROM shared), children AS (
  SELECT substr(sort_key,1,depth+1) prefix,substr(sort_key,1,depth) parent,COUNT(*) total
  FROM keys CROSS JOIN split_at GROUP BY substr(sort_key,1,depth+1),substr(sort_key,1,depth)
  UNION ALL SELECT substr(first,1,shared.depth),substr(first,1,shared.depth-1),NEW.total
  FROM shared CROSS JOIN ends WHERE shared.depth>length(NEW.prefix)
 )
 SELECT NEW.collection_id,NEW.library_id,NEW.scope,NEW.ordering,prefix,parent,total,CASE WHEN total>%[2]d THEN 1 ELSE 0 END FROM children;
 UPDATE plugin_collection_rank_buckets SET split=1 WHERE %[3]s AND prefix=NEW.prefix;`, collectionRankMatch("r", "NEW"), collectionRankBucketSize, collectionRankMatch("plugin_collection_rank_buckets", "NEW"))
	// Remove rows before changing their indexed key; the counting triggers
	// use the same key for insert, delete, and rebuild.
	removeItem := `DELETE FROM plugin_collection_rank_rows WHERE collection_id=OLD.collection_id AND item_ref=OLD.item_ref;`
	const newItem = `SELECT * FROM plugin_collection_items WHERE collection_id=NEW.collection_id AND item_ref=NEW.item_ref`
	const oldFieldItem = `SELECT * FROM plugin_collection_items WHERE collection_id=OLD.collection_id AND item_ref=OLD.item_ref`
	addItem := collectionRankEntries(dialect, newItem) + collectionRankMissing(dialect, newItem, "")
	addNumeric := collectionRankNumeric(dialect, `SELECT * FROM plugin_collection_fields WHERE collection_id=NEW.collection_id AND item_ref=NEW.item_ref AND field=NEW.field`)
	removeNumeric := `DELETE FROM plugin_collection_rank_rows WHERE collection_id=OLD.collection_id AND item_ref=OLD.item_ref AND ordering='field:'||OLD.field;`
	removeMissing := `DELETE FROM plugin_collection_rank_rows WHERE collection_id=NEW.collection_id AND item_ref=NEW.item_ref AND ordering='missing:'||NEW.field;`
	addMissing := collectionRankMissing(dialect, oldFieldItem, " AND sort.value='field:'||OLD.field")
	readdNumeric := collectionRankNumeric(dialect, `SELECT * FROM plugin_collection_fields WHERE collection_id=NEW.collection_id AND item_ref=NEW.item_ref`)
	for _, t := range []struct{ table, event, name, when, body string }{
		{"plugin_collection_rank_rows", "INSERT", "bucket_add", "", add},
		{"plugin_collection_rank_rows", "DELETE", "bucket_remove", "", remove},
		{"plugin_collection_rank_buckets", "UPDATE OF total", "split", fmt.Sprintf("NEW.total>%d AND NEW.split=0", collectionRankBucketSize), split},
		{"plugin_collection_items", "INSERT", "rank_add", "NEW.live=1", addItem + readdNumeric},
		{"plugin_collection_items", "DELETE", "rank_remove", "OLD.live=1", removeItem},
		{"plugin_collection_items", "UPDATE", "rank_change", `OLD.live<>NEW.live OR (NEW.live=1 AND (OLD.library_id<>NEW.library_id OR OLD.level<>NEW.level OR OLD.parent_ref<>NEW.parent_ref OR OLD.sort_title<>NEW.sort_title OR OLD.added_at<>NEW.added_at OR OLD.released<>NEW.released OR OLD.year<>NEW.year OR OLD.rating<>NEW.rating OR OLD.idx<>NEW.idx))`, removeItem + addItem + readdNumeric},
		{"plugin_collection_fields", "INSERT", "rank_add", "", removeMissing + addNumeric},
		{"plugin_collection_fields", "DELETE", "rank_remove", "", removeNumeric + addMissing},
		{"plugin_collection_fields", "UPDATE", "rank_change", "OLD.field<>NEW.field OR OLD.library_id<>NEW.library_id OR OLD.v_int<>NEW.v_int OR OLD.v_real<>NEW.v_real", removeNumeric + addMissing + removeMissing + addNumeric},
	} {
		body := t.body
		if dialect == store.Postgres {
			body = strings.ReplaceAll(body, "CAST('' AS TEXT)", `CAST('' AS TEXT) COLLATE "C"`)
			body = strings.ReplaceAll(body, "CAST('~' AS TEXT)", `CAST('~' AS TEXT) COLLATE "C"`)
		}
		if t.table == "plugin_collection_rank_buckets" {
			ddl += collectionDerivedTrigger(dialect, t.table, t.event, t.name, t.when, body)
		} else {
			ddl += collectionIncrementalTrigger(dialect, t.table, t.event, t.name, t.when, body)
		}
	}
	return ddl
}

func collectionRankText(dialect store.Dialect, field string) string {
	if dialect == store.Postgres {
		return "encode(convert_to(" + field + ",'UTF8'),'hex')"
	}
	return "lower(hex(" + field + "))"
}

func collectionRankEntries(dialect store.Dialect, seed string) string {
	var statements []string
	for _, ord := range []string{"sort_title", "added_at", "released", "year", "rating", "idx"} {
		text, integer, real, key := "''", "0", "0", ""
		switch ord {
		case "sort_title":
			text = "r." + ord
			key = collectionRankText(dialect, text)
		case "rating":
			real = "r." + ord
			key = "collection_rank_float(" + real + ")"
		default:
			integer = "r." + ord
			key = "collection_rank_integer(" + integer + ")"
		}
		statements = append(statements, `SELECT r.collection_id,r.library_id,`+
			`CASE s.n WHEN 1 THEN 'level:'||r.level WHEN 2 THEN 'root' ELSE '' END,'`+ord+`',`+key+
			`||'!'||`+collectionRankText(dialect, "r.item_ref")+`,r.item_ref,`+text+","+integer+","+real+
			` FROM source r CROSS JOIN (SELECT 0 n UNION ALL SELECT 1 UNION ALL SELECT 2) s WHERE r.live=1 AND (s.n<>2 OR r.parent_ref='')`)
	}
	return "INSERT INTO plugin_collection_rank_rows WITH source AS (" + seed + "), rank_keys(collection_id,library_id,scope,ordering,sort_key,item_ref,v_text,v_int,v_real) AS (" +
		strings.Join(statements, " UNION ALL ") + ") SELECT * FROM rank_keys WHERE length(sort_key)<=2200 ON CONFLICT DO NOTHING;"
}

func collectionRankNumeric(dialect store.Dialect, seed string) string {
	// Each kind declares a numeric field's type once. Floats and integers
	// retain their distinct ordering and integer precision.
	fields := `JOIN json_each(k.decl,'$.fields') d ON json_extract(d.value,'$.key')=f.field
 JOIN json_each(k.decl,'$.browse.sorts') ds ON ds.value='field:'||f.field`
	floatType := `json_extract(d.value,'$.type')='float'`
	if dialect == store.Postgres {
		fields = `JOIN LATERAL jsonb_array_elements(CAST(k.decl AS jsonb)->'fields') d(value) ON d.value->>'key'=f.field
 JOIN LATERAL jsonb_array_elements_text(CAST(k.decl AS jsonb)->'browse'->'sorts') ds(value) ON ds.value='field:'||f.field`
		floatType = `d.value->>'type'='float'`
	}
	return `INSERT INTO plugin_collection_rank_rows WITH source AS (` + seed + `)
 SELECT f.collection_id,f.library_id,CASE s.n WHEN 1 THEN 'level:'||r.level WHEN 2 THEN 'root' ELSE '' END,'field:'||f.field,
 (CASE WHEN ` + floatType + ` THEN collection_rank_float(f.v_real) ELSE collection_rank_integer(f.v_int) END)||'!'||` + collectionRankText(dialect, "f.item_ref") + `,
 f.item_ref,'',f.v_int,f.v_real
 FROM source f JOIN plugin_collection_items r ON r.collection_id=f.collection_id AND r.item_ref=f.item_ref
 JOIN plugin_kinds k ON k.library_id=f.library_id ` + fields + `
 CROSS JOIN (SELECT 0 n UNION ALL SELECT 1 UNION ALL SELECT 2) s WHERE r.live=1 AND (s.n<>2 OR r.parent_ref='')
 ON CONFLICT DO NOTHING;`
}

func collectionRankMissing(dialect store.Dialect, seed, predicate string) string {
	sorts := `CROSS JOIN json_each(k.decl,'$.browse.sorts') sort`
	if dialect == store.Postgres {
		sorts = `CROSS JOIN LATERAL jsonb_array_elements_text(CAST(k.decl AS jsonb)->'browse'->'sorts') sort(value)`
	}
	return `INSERT INTO plugin_collection_rank_rows WITH source AS (` + seed + `)
 SELECT r.collection_id,r.library_id,CASE s.n WHEN 1 THEN 'level:'||r.level WHEN 2 THEN 'root' ELSE '' END,'missing:'||substr(sort.value,7),
 ` + collectionRankText(dialect, "r.sort_title") + `||'!'||` + collectionRankText(dialect, "r.item_ref") + `,r.item_ref,r.sort_title,0,0
 FROM source r JOIN plugin_kinds k ON k.library_id=r.library_id ` + sorts + `
 CROSS JOIN (SELECT 0 n UNION ALL SELECT 1 UNION ALL SELECT 2) s
 WHERE r.live=1 AND (s.n<>2 OR r.parent_ref='') AND substr(sort.value,1,6)='field:'
 AND length(` + collectionRankText(dialect, "r.sort_title") + `)+length(` + collectionRankText(dialect, "r.item_ref") + `)+1<=2200
 AND NOT EXISTS(SELECT 1 FROM plugin_collection_fields f WHERE f.collection_id=r.collection_id AND f.item_ref=r.item_ref AND f.field=substr(sort.value,7))` + predicate + `
 ON CONFLICT DO NOTHING;`
}

func seedCollectionRanks(ctx context.Context, tx *sql.Tx, dialect store.Dialect) error {
	if _, err := tx.ExecContext(ctx, `INSERT INTO plugin_collection_rank_builds SELECT DISTINCT collection_id FROM plugin_collection_items WHERE TRUE ON CONFLICT DO NOTHING`); err != nil {
		return err
	}
	return rebuildCollectionRankBuckets(ctx, tx, dialect, 0)
}

func collectionRankScopeFor(q BrowseQuery) string {
	if len(q.Levels) > 1 {
		// The all-level rank is usable when these levels cover the complete
		// collection. Compare bucket totals with the scoped tally below.
		return ""
	}
	if len(q.Levels) == 1 {
		return "level:" + strings.TrimSpace(q.Levels[0])
	}
	if level := strings.TrimSpace(q.Level); level != "" {
		return "level:" + level
	}
	if !q.AnyLevel {
		return "root"
	}
	return ""
}

func (s *Service) skipRankedCollection(ctx context.Context, q BrowseQuery, col, kind string, desc bool, n, expected int) (string, int, bool, error) {
	opts := &sql.TxOptions{ReadOnly: true}
	if store.DialectOf(s.db) == store.Postgres {
		opts.Isolation = sql.LevelRepeatableRead
	}
	tx, err := s.db.BeginTx(ctx, opts)
	if err != nil {
		return "", 0, false, err
	}
	defer tx.Rollback()
	group := []any{q.CollectionID, int64(q.LibraryID), collectionRankScopeFor(q), col}
	valued, err := collectionRankTotal(ctx, tx, group)
	if err != nil {
		return "", 0, false, err
	}
	var missingGroup []any
	total := valued
	if kind == "field" {
		missingGroup = []any{group[0], group[1], group[2], "missing:" + strings.TrimPrefix(col, "field:")}
		missing, err := collectionRankTotal(ctx, tx, missingGroup)
		if err != nil {
			return "", 0, false, err
		}
		total += missing
	}
	// A kind declaration may have changed since its projection was rebuilt.
	// Likewise, combinations of levels need the complete ordering coverage.
	if total != expected {
		return "", 0, false, nil
	}
	if n >= total {
		return "", total, true, nil
	}

	offset, backward := n-1, desc
	cursor := browseCursor{Sort: col, Desc: desc}
	if kind == "field" && n >= valued {
		cursor.Phase = 1
		if n == valued {
			cursor.StartPhase = true
			return encodeBrowseCursor(cursor), n, true, nil
		}
		group, offset, backward = missingGroup, n-valued-1, false
	}
	ref, value, err := collectionRankBoundary(ctx, tx, group, backward, offset)
	if err != nil {
		return "", 0, false, err
	}
	if kind != "field" {
		cursor = newBrowseCursor(col, desc, ref, value)
	} else {
		cursor.ItemRef, cursor.StrVal, cursor.IntVal, cursor.FloatVal = ref, value.Str, value.Int, value.Float
	}
	return encodeBrowseCursor(cursor), n, true, nil
}

func collectionRankTotal(ctx context.Context, tx *sql.Tx, group []any) (int, error) {
	var total int
	err := tx.QueryRowContext(ctx, `SELECT total FROM plugin_collection_rank_buckets WHERE `+collectionRankGroupWhere+` AND prefix=''`, group...).Scan(&total)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return total, err
}

// The count path and leaf seek use the same read snapshot. The only
// physical OFFSET is the remaining position inside the selected leaf.
func collectionRankBoundary(ctx context.Context, tx *sql.Tx, group []any, desc bool, offset int) (string, browseSortValue, error) {
	var val browseSortValue
	dir, op := "ASC", ">="
	if desc {
		dir, op = "DESC", "<"
	}
	parent := "~"
	for {
		rows, err := tx.QueryContext(ctx, `SELECT prefix,total,split FROM plugin_collection_rank_buckets WHERE `+collectionRankGroupWhere+` AND parent=? ORDER BY prefix `+dir, append(group, parent)...)
		if err != nil {
			return "", val, err
		}
		var prefix string
		var found bool
		var split int
		for rows.Next() {
			var size int
			if err = rows.Scan(&prefix, &size, &split); err != nil {
				rows.Close()
				return "", val, err
			}
			if offset < size {
				found = true
				break
			}
			offset -= size
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return "", val, err
		}
		if !found {
			return "", val, fmt.Errorf("collection rank bucket missing for %s", group[3])
		}
		if split != 0 {
			parent = prefix
			continue
		}
		if desc {
			prefix += "~"
		}
		var ref string
		err = tx.QueryRowContext(ctx, `SELECT item_ref,v_text,v_int,v_real FROM plugin_collection_rank_rows WHERE `+collectionRankGroupWhere+
			` AND sort_key`+op+`? ORDER BY sort_key `+dir+` LIMIT 1 OFFSET ?`, append(group, prefix, offset)...).Scan(&ref, &val.Str, &val.Int, &val.Float)
		return ref, val, err
	}
}
