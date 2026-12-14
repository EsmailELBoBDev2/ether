package catalog

import (
	"context"
	"database/sql"
	"strings"
	"time"

	"github.com/braedonsaunders/ether/internal/namematch"
	"github.com/braedonsaunders/ether/internal/store"
)

type postgresSearchIndex struct {
	name, table, keys, where string
}

var postgresSearchIndexes = []postgresSearchIndex{
	{"catalog_titles_unicode_trgm", "catalog_titles", `(ether_search_key(ether_search_lower(title)) %s, ether_search_key(ether_search_lower(original_title)) %s)`, ""},
	{"catalog_alt_titles_unicode_trgm", "catalog_alt_titles", `(ether_search_key(ether_search_lower(title)) %s)`, ""},
	{"catalog_person_names_unicode_trgm", "catalog_person_names", `(ether_search_key(search_terms) %s)`, " WHERE credits>0"},
	{"catalog_franchises_unicode_trgm", "catalog_franchises", `(ether_search_key(ether_search_lower(name)) %s)`, " WHERE member_count>=2 AND name<>''"},
	{"catalog_collections_unicode_trgm", "catalog_collections", `(ether_search_key(ether_search_lower(name)) %s)`, ""},
}

func init() {
	store.RegisterAfter("catalog_unicode_fold", "search_unicode")
	store.Register("catalog_unicode_fold", 2, `SELECT 1;`)
	ddl := namematch.PostgresFoldFunction()
	for _, index := range postgresSearchIndexes {
		// An empty install can build these immediately. On upgrades the
		// catalogue worker builds them concurrently with normal reads/writes.
		ddl += `
DO $$ DECLARE opclass text;
BEGIN
 SELECT quote_ident(n.nspname)||'.gin_trgm_ops' INTO opclass
 FROM pg_extension e JOIN pg_namespace n ON n.oid=e.extnamespace WHERE e.extname='pg_trgm';
 IF opclass IS NOT NULL AND NOT EXISTS (SELECT 1 FROM ` + index.table + `) THEN
  EXECUTE format('CREATE INDEX ` + index.name + ` ON ` + index.table + ` USING gin ` + strings.ReplaceAll(index.keys+index.where, "'", "''") + `', opclass` + strings.Repeat(", opclass", strings.Count(index.keys, "%s")-1) + `);
 END IF;
END $$;`
	}
	store.RegisterDialect("catalog_unicode_fold", 2, store.Postgres, ddl)
}

func postgresTitleIndexesReady(ctx context.Context, db *sql.DB) bool {
	var ready bool
	_ = db.QueryRowContext(ctx, `SELECT COUNT(*)=2 FROM pg_index WHERE indisvalid AND indexrelid IN
		(to_regclass('catalog_titles_unicode_trgm'),to_regclass('catalog_alt_titles_unicode_trgm'))`).Scan(&ready)
	return ready
}

func (c *Catalog) runPostgresSearchIndexes(ctx context.Context) {
	if store.DialectOf(c.db) != store.Postgres {
		return
	}
	for ctx.Err() == nil {
		ready, err := c.ensurePostgresSearchIndexes(ctx)
		if ready {
			c.pgSearchReady.Store(true)
			c.writeGen.Add(1)
			return
		}
		if err != nil && ctx.Err() == nil {
			c.log.Warn("catalog: Unicode search indexes", "err", err)
		}
		timer := time.NewTimer(30 * time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func (c *Catalog) ensurePostgresSearchIndexes(ctx context.Context) (bool, error) {
	opclass, err := store.PostgresTrigramClass(ctx, c.db)
	if err != nil || opclass == "" {
		// Servers without pg_trgm keep the scan path, using the same Unicode fold.
		return err == nil, err
	}
	unlock, acquired, err := store.TrySessionLock(ctx, c.db, "catalog-unicode-search-indexes")
	if err != nil || !acquired {
		return false, err
	}
	defer unlock()
	for _, index := range postgresSearchIndexes {
		def := index.table + ` USING gin ` + strings.ReplaceAll(index.keys, "%s", opclass) + index.where
		if err := store.BuildPostgresIndex(ctx, c.db, index.name, def); err != nil {
			return false, err
		}
	}
	return true, nil
}
