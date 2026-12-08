package catalog

import (
	"context"
	"fmt"
	"time"

	"github.com/braedonsaunders/ether/internal/store"
)

// unicodeFoldIndexes are SQLite-only partial expression indexes covering only
// rows that contain at least one non-ASCII code point. They are built after
// startup (never in a blocking migration) so upgraded catalogues begin serving
// immediately and ASCII rows pay zero index maintenance or query overhead.
// Queries using store.FoldEqSQL / store.FoldInSQL are already correct before
// these indexes finish building and automatically switch to index seeks once
// each index commits with statistics.
type unicodeFoldIndex struct {
	name string
	ddl  string
}

var sqliteUnicodeFoldIndexes = []unicodeFoldIndex{
	{
		name: "catalog_titles_ulower_title",
		ddl:  `CREATE INDEX IF NOT EXISTS catalog_titles_ulower_title ON catalog_titles(type, unicode_lower(title), year) WHERE title GLOB '` + store.SQLiteNonASCIIGlob + `'`,
	},
	{
		name: "catalog_titles_ulower_original",
		ddl:  `CREATE INDEX IF NOT EXISTS catalog_titles_ulower_original ON catalog_titles(type, unicode_lower(original_title), year) WHERE original_title GLOB '` + store.SQLiteNonASCIIGlob + `'`,
	},
	{
		name: "catalog_keywords_ulower",
		ddl:  `CREATE INDEX IF NOT EXISTS catalog_keywords_ulower ON catalog_keywords(unicode_lower(keyword), key) WHERE keyword GLOB '` + store.SQLiteNonASCIIGlob + `'`,
	},
	{
		name: "catalog_genres_ulower",
		ddl:  `CREATE INDEX IF NOT EXISTS catalog_genres_ulower ON catalog_genres(unicode_lower(genre), key) WHERE genre GLOB '` + store.SQLiteNonASCIIGlob + `'`,
	},
	{
		name: "catalog_studios_ulower",
		ddl:  `CREATE INDEX IF NOT EXISTS catalog_studios_ulower ON catalog_studios(unicode_lower(studio), key) WHERE studio GLOB '` + store.SQLiteNonASCIIGlob + `'`,
	},
	{
		name: "catalog_countries_ulower",
		ddl:  `CREATE INDEX IF NOT EXISTS catalog_countries_ulower ON catalog_countries(unicode_lower(country), key) WHERE country GLOB '` + store.SQLiteNonASCIIGlob + `'`,
	},
	{
		name: "catalog_person_names_ulower",
		ddl:  `CREATE INDEX IF NOT EXISTS catalog_person_names_ulower ON catalog_person_names(unicode_lower(name), person_tmdb) WHERE name GLOB '` + store.SQLiteNonASCIIGlob + `'`,
	},
	{
		name: "catalog_studio_names_ulower",
		ddl:  `CREATE INDEX IF NOT EXISTS catalog_studio_names_ulower ON catalog_studio_names(unicode_lower(studio), titles, studio) WHERE studio GLOB '` + store.SQLiteNonASCIIGlob + `'`,
	},
}

const unicodeFoldIndexesMetaKey = "unicode_fold_indexes"

// EnsureUnicodeFoldIndexes builds the SQLite partial unicode_lower() indexes
// now (benchmarks and tests; startFeatureWorkers and Maintain run it in the
// background on SQLite). It is a no-op on PostgreSQL and idempotent once built.
func (c *Catalog) EnsureUnicodeFoldIndexes(ctx context.Context) error {
	return c.ensureUnicodeFoldIndexes(ctx)
}

func (c *Catalog) ensureUnicodeFoldIndexes(ctx context.Context) error {
	if store.DialectOf(c.db) == store.Postgres {
		return nil
	}
	if c.unicodeFoldIndexesReady.Load() {
		return nil
	}
	c.schemaWorkMu.Lock()
	defer c.schemaWorkMu.Unlock()
	if c.unicodeFoldIndexesReady.Load() {
		return nil
	}
	if c.getMeta(ctx, unicodeFoldIndexesMetaKey) == "1" {
		c.unicodeFoldIndexesReady.Store(true)
		return nil
	}
	if c.tierSchemaPending(ctx) {
		return nil
	}
	started := time.Now()
	for _, idx := range sqliteUnicodeFoldIndexes {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := store.CreateIndexAnalyzed(ctx, c.db, idx.name, idx.ddl); err != nil {
			return fmt.Errorf("catalog: build %s: %w", idx.name, err)
		}
	}
	if _, err := c.db.ExecContext(ctx, `INSERT INTO catalog_meta(k,v) VALUES(?, '1') ON CONFLICT(k) DO UPDATE SET v=excluded.v`, unicodeFoldIndexesMetaKey); err != nil {
		return err
	}
	c.unicodeFoldIndexesReady.Store(true)
	c.log.Info("catalog: unicode fold partial indexes ready", "count", len(sqliteUnicodeFoldIndexes), "took", time.Since(started).Round(time.Millisecond))
	return nil
}
