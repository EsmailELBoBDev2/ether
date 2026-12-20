package catalog

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/braedonsaunders/ether/internal/store"
)

// Popularity leaves catalog_titles' indexes (rank.go). Six indexes that
// carried it as an order or covered column are replaced by ones without
// it, and catalog_titles_console_pop_page is dropped outright (its paths
// read the rank). catalog_titles_type_browse_pop becomes a partial index
// over seasons and episodes (no TMDB popularity, so no churn). One index
// keeps popularity: the partial catalog_titles_movie_year_pending, whose
// entries are only the movies whose year is unchecked.
//
// The swap runs after start, once the rank is built: each new index is
// built on its own (PostgreSQL: CREATE INDEX CONCURRENTLY, which takes no
// write lock), queries move to it, and the old one is dropped
// (PostgreSQL: DROP INDEX CONCURRENTLY). A migration cannot do this: it
// runs in one transaction, and on PostgreSQL a 1.3M-row index build there
// blocks every catalogue write until the whole upgrade commits.

type titleIndexSwap struct{ old, replacement, def string }

// childPopPartial is catalog_titles_child_pop's WHERE term. A query that
// should use the index must repeat it word for word.
const childPopPartial = "type IN ('season','episode')"

var titleIndexSwaps = []titleIndexSwap{
	{"catalog_titles_type_browse_year", "catalog_titles_type_year", "(type, browsable, adult, year DESC, key)"},
	{"catalog_titles_type_browse_lang", "catalog_titles_type_lang", "(type, browsable, adult, language, key)"},
	{"catalog_titles_type_browse_runtime", "catalog_titles_type_runtime", "(type, browsable, adult, runtime_sec, key)"},
	{"catalog_titles_console_status", "catalog_titles_type_status", "(type, browsable, adult, status, key)"},
	{"catalog_titles_console_year_title_page", "catalog_titles_console_year_title", "(type, browsable, adult, year DESC, sort_title ASC, key, rating, runtime_sec, language, vote_count, release_known, released_ts)"},
	// The warm-up queue holds only undetailed titles, so a popularity
	// change of a detailed title writes nothing to it.
	{"catalog_titles_browse_warm", "catalog_titles_warm_queue", "(popularity DESC, vote_count DESC) WHERE detail=0 AND browsable=1 AND adult=0"},
	// Seasons and episodes have no TMDB popularity, so their index never
	// churns; movies and shows are ordered by the rank.
	{"catalog_titles_type_browse_pop", "catalog_titles_child_pop", "(type, browsable, popularity DESC) WHERE " + childPopPartial},
	{"catalog_titles_console_pop_page", "", ""},
}

// indexHint is " INDEXED BY name" for the index that serves name's role
// now: name itself until the swap, then its replacement, or nothing when
// the role moved to the rank. PostgreSQL never takes hints.
func (c *Catalog) indexHint(name string) string {
	return c.indexedBy(name)
}

func (c *Catalog) loadTitleIndexState(ctx context.Context) {
	var v string
	if c.db.QueryRowContext(ctx, `SELECT v FROM catalog_meta WHERE k='title_indexes_swapped'`).Scan(&v) == nil {
		c.titleIndexesSwapped.Store(true)
	}
}

// swapTitleIndexes builds the replacements, records the swap, and drops the
// old indexes. It is idempotent: each step is IF [NOT] EXISTS, and a
// PostgreSQL build a crash left INVALID is dropped and built again.
//
// The swap is recorded before the first old index is dropped. From then on
// store.RepairMissingIndexes no longer expects the old ones (index_rules.go),
// so it never rebuilds one this drops. A crash between the record and the
// drops leaves old indexes behind; the next call finds and drops them.
func (c *Catalog) swapTitleIndexes(ctx context.Context) error {
	c.schemaWorkMu.Lock()
	defer c.schemaWorkMu.Unlock()
	// A paused/failed copy retains its schema snapshot across restarts.
	// Do not change canonical index names until cleanup has replayed it.
	if c.tierSchemaPending(ctx) {
		return nil
	}
	if c.titleIndexOldsGone.Load() || !c.rankReady.Load() {
		return nil
	}
	pg := store.DialectOf(c.db) == store.Postgres
	started := time.Now()
	swapped := c.titleIndexesSwapped.Load()
	if swapped {
		// Recorded earlier: only old indexes a crash left may remain.
		left, err := c.titleIndexOldsLeft(ctx)
		if err != nil {
			return err
		}
		if !left {
			c.titleIndexOldsGone.Store(true)
			return nil
		}
	}
	if pg {
		releases := c.titleIndexReleases.Load()
		ready, busy, err := store.TryPostgresIndexBuildOrWait(ctx, c.db, func(conn *sql.Conn) error {
			if !swapped {
				for _, s := range titleIndexSwaps {
					if s.replacement == "" {
						continue
					}
					if err := store.BuildPostgresIndex(ctx, conn, s.replacement, `catalog_titles`+s.def); err != nil {
						return err
					}
				}
				if err := c.recordTitleIndexSwap(ctx); err != nil {
					return err
				}
			}
			for _, s := range titleIndexSwaps {
				if err := store.DropPostgresIndex(ctx, conn, s.old); err != nil {
					return fmt.Errorf("catalog: %w", err)
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
		if !ready {
			// Another build holds the session: run when it is released
			// (IndexBuildReleased), not at the next hourly turn, which
			// could keep meeting builds that run back to back.
			if busy {
				c.waitForTitleIndexRelease(releases)
			}
			return errTitleIndexSwapDeferred
		}
	} else {
		if !swapped {
			for _, s := range titleIndexSwaps {
				if s.replacement == "" {
					continue
				}
				// Publish the replacement and its statistics together so per-show
				// queries do not pick a type-leading index without statistics.
				if err := store.CreateIndexAnalyzed(ctx, c.db, s.replacement, `CREATE INDEX IF NOT EXISTS `+s.replacement+` ON catalog_titles`+s.def); err != nil {
					return fmt.Errorf("catalog: build %s: %w", s.replacement, err)
				}
			}
			if err := c.recordTitleIndexSwap(ctx); err != nil {
				return err
			}
		}
		for _, s := range titleIndexSwaps {
			if _, err := c.db.ExecContext(ctx, `DROP INDEX IF EXISTS `+s.old); err != nil {
				return fmt.Errorf("catalog: drop %s: %w", s.old, err)
			}
		}
	}
	c.titleIndexOldsGone.Store(true)
	c.log.Info("catalog: popularity left the title indexes", "took", time.Since(started).Round(time.Millisecond), "replaced", strings.Join(swapNames(), ","))
	return nil
}

// errTitleIndexSwapDeferred is a swap that did not run for another index
// build, or met a lock: it is not a failure, the swap runs again.
var errTitleIndexSwapDeferred = errors.New("catalog: title index swap deferred due to a database lock")

// deferredSwap is err without a deferred swap, which is logged instead.
func (c *Catalog) deferredSwap(err error) error {
	if !errors.Is(err, errTitleIndexSwapDeferred) {
		return err
	}
	c.log.Info("catalog: title index swap deferred", "err", err)
	return nil
}

func (c *Catalog) waitForTitleIndexRelease(releases uint64) <-chan struct{} {
	c.titleIndexSwapWaits.Store(true)
	// A release can arrive between the failed lock attempt and this
	// registration. Check again with the waiter visible to the callback.
	if c.titleIndexReleases.Load() != releases {
		return c.resumeTitleIndexSwap()
	}
	return nil
}

// IndexBuildReleased runs a title index swap that found the index-build
// session held, now that its holder released it (store.OnIndexBuildReleased,
// or another node of the cluster). The returned channel closes when that
// swap has run; it is nil when no swap waited.
func (c *Catalog) IndexBuildReleased() <-chan struct{} {
	c.titleIndexReleases.Add(1)
	return c.resumeTitleIndexSwap()
}

func (c *Catalog) resumeTitleIndexSwap() <-chan struct{} {
	if !c.titleIndexSwapWaits.CompareAndSwap(true, false) || !c.beginBackground() {
		return nil
	}
	ran := make(chan struct{})
	go func() {
		defer close(ran)
		defer c.background.Done()
		ctx, cancel := c.shutdownContext(context.Background())
		defer cancel()
		if err := c.deferredSwap(c.swapTitleIndexes(ctx)); err != nil && ctx.Err() == nil {
			c.log.Warn("catalog: replace popularity indexes", "err", err)
		}
	}()
	return ran
}

// recordTitleIndexSwap records that the replacements are built; queries
// name them from here on.
func (c *Catalog) recordTitleIndexSwap(ctx context.Context) error {
	if _, err := c.db.ExecContext(ctx, `INSERT INTO catalog_meta(k,v) VALUES('title_indexes_swapped',?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`, fmt.Sprint(c.now().Unix())); err != nil {
		return err
	}
	c.titleIndexesSwapped.Store(true)
	c.writeGen.Add(1)
	return nil
}

// titleIndexOldsLeft reports whether any index the swap drops is still in
// the schema. It reads the system catalog only.
func (c *Catalog) titleIndexOldsLeft(ctx context.Context) (bool, error) {
	names := swapNames()
	args := make([]any, len(names))
	for i, name := range names {
		args[i] = name
	}
	query := `SELECT EXISTS(SELECT 1 FROM main.sqlite_schema WHERE type='index' AND name IN (` + store.Placeholders(len(args)) + `))`
	if store.DialectOf(c.db) == store.Postgres {
		query = `SELECT EXISTS(SELECT 1 FROM pg_class WHERE relkind='i' AND relnamespace=to_regnamespace(current_schema()) AND relname IN (` + store.Placeholders(len(args)) + `))`
	}
	var left bool
	err := c.db.QueryRowContext(ctx, query, args...).Scan(&left)
	return left, err
}

func swapNames() []string {
	var out []string
	for _, s := range titleIndexSwaps {
		out = append(out, s.old)
	}
	return out
}

// ReplacePopularityIndexes runs the post-start index swap now (benchmarks
// and tools; Run does it once the rank is built).
func (c *Catalog) ReplacePopularityIndexes(ctx context.Context) error { return c.swapTitleIndexes(ctx) }

// SetRankReady turns the rank's read paths on or off, so a benchmark can
// compare the same pages both ways. Production sets it by building the
// rank.
func (c *Catalog) SetRankReady(on bool) {
	c.rankReady.Store(on)
	c.writeGen.Add(1)
}
