package store

import (
	"context"
	"database/sql"
	"encoding/hex"
	"strings"
	"unicode"
)

const postgresTrigramClassSQL = `SELECT quote_ident(n.nspname)||'.gin_trgm_ops'
	FROM pg_extension e JOIN pg_namespace n ON n.oid=e.extnamespace WHERE e.extname='pg_trgm'`

// pg_trgm belongs to the database, even when its objects live in a different
// schema. Serialize first installation across schema-specific migrations.
const postgresTrigramInstall = `
 IF NOT EXISTS (SELECT 1 FROM pg_extension WHERE extname='pg_trgm') THEN
  PERFORM pg_advisory_xact_lock(1165256818::bigint);
  %s
 END IF;`

// PostgresTrigramDDL builds optional indexes used by the initial catalogue
// migrations. Each statement uses %1$s for the extension's operator class.
func PostgresTrigramDDL(indexes ...string) string {
	var ddl strings.Builder
	ddl.WriteString(`DO $$ DECLARE opclass text;
BEGIN`)
	ddl.WriteString(strings.Replace(postgresTrigramInstall, "%s", `CREATE EXTENSION IF NOT EXISTS pg_trgm;`, 1))
	ddl.WriteString(`
 SELECT (` + postgresTrigramClassSQL + `) INTO opclass;
 IF opclass IS NOT NULL THEN`)
	for _, index := range indexes {
		ddl.WriteString("\n  EXECUTE format('" + strings.ReplaceAll(index, "'", "''") + "', opclass);")
	}
	ddl.WriteString(`
 END IF;
EXCEPTION WHEN OTHERS THEN
 RAISE NOTICE 'catalog: pg_trgm indexes unavailable: %', SQLERRM;
END $$;`)
	return ddl.String()
}

func init() {
	var upper, lower strings.Builder
	for _, span := range unicode.CaseRanges {
		for cp := span.Lo; cp <= span.Hi; cp++ {
			r := rune(cp)
			if folded := unicode.ToLower(r); folded != r {
				upper.WriteRune(r)
				lower.WriteRune(folded)
			}
		}
	}
	Register("search_unicode", 1, `SELECT 1;`)
	RegisterDialect("search_unicode", 1, Postgres, `
CREATE FUNCTION ether_search_lower(text) RETURNS text
LANGUAGE sql IMMUTABLE STRICT PARALLEL SAFE AS $$
 SELECT CASE WHEN octet_length($1)=length($1)
 THEN translate($1,'ABCDEFGHIJKLMNOPQRSTUVWXYZ','abcdefghijklmnopqrstuvwxyz')
 ELSE translate($1,'`+upper.String()+`','`+lower.String()+`') END
$$;
CREATE FUNCTION ether_search_key(text) RETURNS text
LANGUAGE sql IMMUTABLE STRICT PARALLEL SAFE AS $$
 SELECT encode(convert_to($1,'UTF8'),'hex')
$$;`)
}

// PostgresSearchPattern supplies ASCII trigrams even for UTF-8 text under C.
// A match must be rechecked against the folded text, since a hex substring can
// start at the second digit of a byte.
func PostgresSearchPattern(folded string) string {
	return "%" + hex.EncodeToString([]byte(folded)) + "%"
}

// PostgresTrigramClass returns the extension's qualified GIN operator class.
// Its schema may differ from the application's search path.
func PostgresTrigramClass(ctx context.Context, db *sql.DB) (string, error) {
	var name string
	err := db.QueryRowContext(ctx, `SELECT COALESCE((`+postgresTrigramClassSQL+`), '')`).Scan(&name)
	return name, err
}

func PostgresIndexValid(ctx context.Context, db *sql.DB, name string) (bool, error) {
	var valid bool
	err := db.QueryRowContext(ctx, `SELECT COALESCE((SELECT indisvalid FROM pg_index WHERE indexrelid=to_regclass(?)),false)`, name).Scan(&valid)
	return valid, err
}

// BuildPostgresIndex replaces a failed concurrent build before retrying it.
// Callers serialize builders with a session lock. name and definition are DDL
// supplied by the component.
func BuildPostgresIndex(ctx context.Context, db *sql.DB, name, definition string) error {
	valid, err := PostgresIndexValid(ctx, db, name)
	if err != nil || valid {
		return err
	}
	if _, err = db.ExecContext(ctx, `DROP INDEX CONCURRENTLY IF EXISTS `+name); err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, `CREATE INDEX CONCURRENTLY `+name+` ON `+definition)
	return err
}
