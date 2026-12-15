package catalog

import (
	"context"
	"database/sql"
	"strings"
)

// pgCatalogSeed is a catalog_titles column that a migration fills from
// other rows. On PostgreSQL an UPDATE of every episode writes a new row
// version and one entry in each of the table's indexes per row (about 45
// indexes cover episodes); on a large catalogue that is hours of random
// reads inside the upgrade transaction. A table rewrite instead builds
// every index once, in bulk. So the column is added as a stored generated
// column, which PostgreSQL computes during the rewrite, and then turned
// into an ordinary column (DROP EXPRESSION changes only the catalogue).
//
// When catalog/93 is pending it already rewrites catalog_titles, and the
// seeded columns ride along in that rewrite at no extra cost.
type pgCatalogSeed struct {
	column  string
	sqlType string // TEXT or BIGINT
	zero    string // the column default and the value of rows not in source
	// source selects (key, v) with unique keys, before the rewrite.
	source string
	// arg is the row expression looked up as key in source. A NULL arg
	// leaves the row at zero.
	arg string
}

var episodeShowSortSeed = pgCatalogSeed{
	column:  "episode_show_sort_title",
	sqlType: "TEXT",
	zero:    "''",
	source:  `SELECT key, sort_title FROM catalog_titles WHERE type='show' AND sort_title<>''`,
	arg:     "CASE WHEN type='episode' THEN show_key END",
}

func seasonSortSeeds() []pgCatalogSeed {
	const pgNow = "EXTRACT(EPOCH FROM CURRENT_TIMESTAMP)"
	dates := seasonSortDatesCTE(pgNow)
	return []pgCatalogSeed{{
		column:  "season_added_ts",
		sqlType: "BIGINT",
		zero:    "0",
		source:  dates + " SELECT key, added FROM dates WHERE added<>0",
		arg:     "CASE WHEN type='season' THEN key END",
	}, {
		column:  "season_premiere_ts",
		sqlType: "BIGINT",
		zero:    "0",
		source:  dates + " SELECT key, premiere FROM dates WHERE premiere<>0",
		arg:     "CASE WHEN type='season' THEN key END",
	}}
}

// pgRewriteSeeds is every seed catalog/93's rewrite fills.
func pgRewriteSeeds() []pgCatalogSeed {
	return append([]pgCatalogSeed{episodeShowSortSeed}, seasonSortSeeds()...)
}

// pgSeeding is the prepared state of the seeds whose columns are missing.
type pgSeeding struct {
	seeds []pgCatalogSeed
}

func catalogTitleColumnExists(ctx context.Context, tx *sql.Tx, column string) (bool, error) {
	var n int
	err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM pg_attribute
		WHERE attrelid='catalog_titles'::regclass AND attname=? AND attnum>0 AND NOT attisdropped`, column).Scan(&n)
	return n > 0, err
}

// preparePGSeeds stages the lookups of the seeds whose columns do not
// exist yet, and returns the ALTER TABLE subcommands that add them.
func preparePGSeeds(ctx context.Context, tx *sql.Tx, seeds []pgCatalogSeed) (*pgSeeding, []string, error) {
	p := &pgSeeding{}
	var clauses []string
	for _, s := range seeds {
		exists, err := catalogTitleColumnExists(ctx, tx, s.column)
		if err != nil {
			return nil, nil, err
		}
		if exists {
			continue
		}
		table, fn := "catalog_seed_"+s.column, "catalog_seed_"+s.column+"_v"
		// The function reads the temporary table by name; a SQL function
		// body records no dependency on it. Declared IMMUTABLE only so a
		// generated column may call it: it lives for this transaction.
		for _, stmt := range []string{
			"CREATE TEMP TABLE " + table + "(key BIGINT PRIMARY KEY, v " + s.sqlType + " NOT NULL) ON COMMIT DROP",
			"INSERT INTO pg_temp." + table + "(key, v) " + s.source,
			"ANALYZE pg_temp." + table,
			"CREATE FUNCTION " + fn + "(k BIGINT) RETURNS " + s.sqlType +
				" LANGUAGE sql IMMUTABLE STRICT AS $$ SELECT v FROM pg_temp." + table + " WHERE key=k $$",
		} {
			if _, err := tx.ExecContext(ctx, stmt); err != nil {
				return nil, nil, err
			}
		}
		clauses = append(clauses, "ADD COLUMN "+s.column+" "+s.sqlType+
			" NOT NULL GENERATED ALWAYS AS (COALESCE("+fn+"("+s.arg+"),"+s.zero+")) STORED")
		p.seeds = append(p.seeds, s)
	}
	return p, clauses, nil
}

// finish turns the seeded columns into ordinary columns and drops the
// staging objects.
func (p *pgSeeding) finish(ctx context.Context, tx *sql.Tx) error {
	if len(p.seeds) == 0 {
		return nil
	}
	var alter []string
	for _, s := range p.seeds {
		alter = append(alter, "ALTER COLUMN "+s.column+" DROP EXPRESSION", "ALTER COLUMN "+s.column+" SET DEFAULT "+s.zero)
	}
	if _, err := tx.ExecContext(ctx, "ALTER TABLE catalog_titles "+strings.Join(alter, ", ")); err != nil {
		return err
	}
	for _, s := range p.seeds {
		if _, err := tx.ExecContext(ctx, "DROP FUNCTION catalog_seed_"+s.column+"_v(BIGINT); DROP TABLE pg_temp.catalog_seed_"+s.column); err != nil {
			return err
		}
	}
	return nil
}

// seedPGColumns adds and fills the seeds' missing columns in one rewrite
// of its own, for a database where catalog/93 had already been applied.
func seedPGColumns(ctx context.Context, tx *sql.Tx, seeds []pgCatalogSeed) error {
	p, clauses, err := preparePGSeeds(ctx, tx, seeds)
	if err != nil || len(clauses) == 0 {
		return err
	}
	if _, err := tx.ExecContext(ctx, "ALTER TABLE catalog_titles "+strings.Join(clauses, ", ")); err != nil {
		return err
	}
	return p.finish(ctx, tx)
}
