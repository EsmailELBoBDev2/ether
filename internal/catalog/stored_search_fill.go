package catalog

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

// Filling the stored search index of an existing SQLite library.
//
// The postings are clustered by gram and the titles are read by key, so a fill
// in batches of titles writes the whole index again for every batch. This one
// writes it once (store.SQLiteSideFile):
//
//  1. begin creates new, empty tables beside the live ones and starts noting
//     every title and franchise a client changes from then on.
//  2. The names are stored by title in key order, which is the order of every
//     index on them.
//  3. The postings, the frequency of each gram and the spellings are computed
//     and sorted in a side file. Nobody waits for that.
//  4. They are appended to the new tables in short turns, and the one index
//     that is not in their order is built after them, in a turn of its own.
//  5. exchange puts the new tables in the live ones' place in one short
//     transaction, and the titles that changed meanwhile are rebuilt after it,
//     a batch per turn.
//
// The checkpoint (catalog_search_lexicon_progress) moves at the very end, and
// until then searches are answered as before the upgrade. Stopped anywhere,
// the fill starts over.
const (
	fillPostings    = "catalog_search_postings_fill"
	fillFrequency   = "catalog_search_frequency_fill"
	fillSpellings   = "catalog_search_spellings_fill"
	fillChanged     = "catalog_search_fill_changed"
	fillLiveEntry   = "catalog_search_postings_live"
	fillEntry       = "catalog_search_postings_entry"
	fillTitleBatch  = 20_000
	fillAppendBatch = 50_000
)

const fillFrequencyColumns = "gram,documents,movies,shows,seasons,episodes,undated_movies,undated_shows"

const sqliteFillStopNoting = `
DROP TRIGGER IF EXISTS catalog_search_fill_queued;
DROP TRIGGER IF EXISTS catalog_search_fill_requeued;
DROP TRIGGER IF EXISTS catalog_search_fill_title_deleted;
DROP TRIGGER IF EXISTS catalog_search_fill_franchise_deleted;
DROP TRIGGER IF EXISTS catalog_search_fill_alias_added;
DROP TRIGGER IF EXISTS catalog_search_fill_alias_moved;
`

// sqliteFillAbandon removes what a fill that did not reach its end left.
const sqliteFillAbandon = sqliteFillStopNoting + `
DROP TABLE IF EXISTS ` + fillPostings + `;
DROP TABLE IF EXISTS ` + fillFrequency + `;
DROP TABLE IF EXISTS ` + fillSpellings + `;
DROP TABLE IF EXISTS ` + fillChanged + `;
`

// sqliteFillBegin also empties the live tables. They hold what an earlier,
// unfinished fill stored, which nothing reads yet and which this one replaces.
// Clients' writes go on maintaining them, so that every trigger and every
// commit work finds the tables it expects.
func sqliteFillBegin() string {
	note := func(kind, key string) string {
		return "INSERT INTO " + fillChanged + "(kind,key) VALUES(" + kind + "," + key + ") ON CONFLICT(kind,key) DO UPDATE SET key=excluded.key;"
	}
	return sqliteFillAbandon + `
CREATE TABLE ` + fillPostings + sqliteSearchPostingColumns + `
CREATE TABLE ` + fillFrequency + searchFrequencyColumns + `
CREATE TABLE ` + fillSpellings + searchSpellingColumns + `
CREATE TABLE ` + fillChanged + `(kind TEXT NOT NULL, key INTEGER NOT NULL, PRIMARY KEY(kind,key)) WITHOUT ROWID;
CREATE TRIGGER catalog_search_fill_queued AFTER INSERT ON catalog_search_pending BEGIN ` + note("NEW.kind", "NEW.key") + ` END;
CREATE TRIGGER catalog_search_fill_requeued AFTER UPDATE ON catalog_search_pending BEGIN ` + note("NEW.kind", "NEW.key") + ` END;
CREATE TRIGGER catalog_search_fill_title_deleted AFTER DELETE ON catalog_titles BEGIN ` + note("'title'", "OLD.key") + ` END;
CREATE TRIGGER catalog_search_fill_franchise_deleted AFTER DELETE ON catalog_franchises BEGIN ` + note("'franchise'", "OLD.collection_id") + ` END;
CREATE TRIGGER catalog_search_fill_alias_added AFTER INSERT ON catalog_identity_alias BEGIN ` + note("'title'", "NEW.old_key") + ` END;
CREATE TRIGGER catalog_search_fill_alias_moved AFTER UPDATE OF old_key ON catalog_identity_alias BEGIN ` + note("'title'", "NEW.old_key") + note("'title'", "OLD.old_key") + ` END;
DROP TABLE catalog_search_postings;
DROP TABLE catalog_search_frequency;
DROP TABLE catalog_search_spellings;
` + sqliteSearchPostingTable("catalog_search_postings", fillLiveEntry) + storedSearchPostingSchema + sqliteStoredPostingTriggers
}

func init() {
	for _, table := range []string{fillPostings, fillFrequency, fillSpellings, fillChanged} {
		store.RegisterLocalTable(table)
	}
}

// fillStoredSearch is the online fill of catalog_stored_search_lexicon/1.
func (c *Catalog) fillStoredSearch(ctx context.Context, db *sql.DB) error {
	var pending int
	if err := db.QueryRowContext(ctx, `SELECT pending FROM catalog_search_lexicon_progress WHERE id=1`).Scan(&pending); err != nil || pending != 1 {
		return err
	}
	err := store.WithSQLiteSideFile(ctx, db, func(side *store.SQLiteSideFile) error {
		for _, stage := range []struct {
			name string
			run  func() error
		}{
			{"begin", func() error {
				return side.Turns(ctx, func(ctx context.Context, tx *sql.Tx) (bool, error) {
					return true, renameInPlace(ctx, tx, sqliteFillBegin())
				})
			}},
			{"names", func() error { return c.fillStoredNames(ctx, db) }},
			{"compute", func() error { return c.computeStoredPostings(ctx, side) }},
			{"append", func() error { return appendStoredPostings(ctx, side) }},
			{"index", func() error {
				return store.BuildSQLiteIndex(ctx, db, store.SQLiteIndex{Name: fillEntry, Counted: true,
					DDL: "CREATE UNIQUE INDEX " + fillEntry + " ON " + fillPostings + "(key,gram)"})
			}},
			{"exchange", func() error { return exchangeStoredPostings(ctx, side) }},
			{"finish", func() error { return finishStoredFill(ctx, db) }},
		} {
			if err := stage.run(); err != nil {
				return fmt.Errorf("stored search %s: %w", stage.name, err)
			}
			if after := c.fillStageDone; after != nil {
				if err := after(stage.name); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if errors.Is(err, store.ErrNoSideFile) {
		return nil // The chunks fill it.
	}
	return err
}

// fillStoredNames stores the names of every title in key order.
func (c *Catalog) fillStoredNames(ctx context.Context, db *sql.DB) error {
	ctx, paced := store.PacedSQLiteTurns(ctx)
	last, done := core.RatingKey(0), false
	for !done {
		if err := store.RunChunkTx(ctx, db, func(tx *sql.Tx) error {
			var err error
			done, err = paced(func(ctx context.Context, tx *sql.Tx) (bool, error) {
				var high core.RatingKey
				if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(key),0) FROM (SELECT key FROM catalog_titles WHERE key>? ORDER BY key LIMIT ?)`,
					last, store.ChunkRows(ctx, fillTitleBatch)).Scan(&high); err != nil || high == 0 {
					return high == 0, err
				}
				for _, statement := range []string{c.sqliteBatchLexemeInsert(), storedFranchiseMembers} {
					if _, err := tx.ExecContext(ctx, statement, last, high); err != nil {
						return false, err
					}
				}
				last = high
				return false, nil
			})(ctx, tx)
			return err
		}); err != nil {
			return err
		}
	}
	return nil
}

// computeStoredPostings leaves the sorted rows of the three tables in side.
func (c *Catalog) computeStoredPostings(ctx context.Context, side *store.SQLiteSideFile) error {
	const columns = "gram,key,tier,kind,year,undated,band,impact"
	if err := side.Exec(ctx, `CREATE TABLE rows(`+columns+`)`); err != nil {
		return err
	}
	for last := int64(0); ; {
		var high int64
		if err := side.QueryRow(ctx, `SELECT COALESCE(MAX(key),0) FROM (SELECT key FROM live.catalog_titles WHERE key>? ORDER BY key LIMIT ?)`,
			last, fillTitleBatch).Scan(&high); err != nil {
			return err
		}
		if high == 0 {
			break
		}
		if err := side.Exec(ctx, `INSERT INTO rows(`+columns+`) `+c.sqliteBoundedPostingsSQL(">? AND n.key<=?", false), last, high); err != nil {
			return err
		}
		last = high
	}
	for _, statement := range []string{
		`INSERT INTO rows(` + columns + `) ` + c.sqliteBoundedPostingsSQL("", true),
		`CREATE TABLE postings AS SELECT gram,tier,impact,key,kind,year,undated,band FROM rows ORDER BY gram,tier,impact DESC,key`,
		`DROP TABLE rows`,
		// What catalog_search_postings_insert counts.
		`CREATE TABLE frequency AS SELECT gram,COUNT(*) AS documents,
 SUM(kind='movie') AS movies,SUM(kind='show') AS shows,SUM(kind='season') AS seasons,SUM(kind='episode') AS episodes,
 SUM(CASE WHEN kind='movie' THEN undated ELSE 0 END) AS undated_movies,SUM(CASE WHEN kind='show' THEN undated ELSE 0 END) AS undated_shows
 FROM postings GROUP BY gram ORDER BY gram`,
		// What catalog_search_spellings_insert stores.
		`CREATE TABLE spellings AS SELECT DISTINCT s.value AS signature,substr(f.gram,3) AS word
 FROM frequency f CROSS JOIN json_each(ether_lexeme_signatures(substr(f.gram,3))) AS s
 WHERE substr(f.gram,1,2)='v:' AND length(f.gram) BETWEEN 5 AND 22 ORDER BY 1,2`,
	} {
		if err := side.Exec(ctx, statement); err != nil {
			return err
		}
	}
	return nil
}

// appendStoredPostings appends the sorted rows to the new tables.
func appendStoredPostings(ctx context.Context, side *store.SQLiteSideFile) error {
	for _, fill := range []struct{ into, columns, from string }{
		{fillPostings, "gram,tier,impact,key,kind,year,undated,band", "postings"},
		{fillFrequency, fillFrequencyColumns, "frequency"},
		{fillSpellings, "signature,word", "spellings"},
	} {
		ctx, paced := store.PacedSQLiteTurns(ctx)
		var last, total int64
		if err := side.QueryRow(ctx, "SELECT COALESCE(MAX(rowid),0) FROM "+fill.from).Scan(&total); err != nil {
			return err
		}
		statement := "INSERT INTO " + fill.into + "(" + fill.columns + ") SELECT " + fill.columns +
			" FROM side." + fill.from + " WHERE rowid>? AND rowid<=? ORDER BY rowid"
		if err := side.Turns(ctx, paced(func(ctx context.Context, tx *sql.Tx) (bool, error) {
			high := last + int64(store.ChunkRows(ctx, fillAppendBatch))
			if _, err := tx.ExecContext(ctx, statement, last, high); err != nil {
				return false, err
			}
			last = high
			return last >= total, nil
		})); err != nil {
			return err
		}
	}
	return nil
}

// exchangeStoredPostings puts the filled tables in the live ones' place. The
// live ones hold only what clients wrote during the fill.
func exchangeStoredPostings(ctx context.Context, side *store.SQLiteSideFile) error {
	stats, err := filledPostingsStatistics(ctx, side)
	if err != nil {
		return err
	}
	return side.Turns(ctx, func(ctx context.Context, tx *sql.Tx) (bool, error) {
		script := sqliteFillStopNoting
		for _, name := range []string{"catalog_search_postings", "catalog_search_frequency", "catalog_search_spellings"} {
			script += "\nDROP TABLE " + name + ";\nALTER TABLE " + name + "_fill RENAME TO " + name + ";"
		}
		if err := renameInPlace(ctx, tx, script+sqliteStoredPostingTriggers); err != nil {
			return false, err
		}
		return true, installSearchStatistics(ctx, tx, stats)
	})
}

// renameInPlace runs a script that drops and renames tables which the
// triggers of other tables name: they name the tables of those names after it
// (exchangeSQLitePostings).
func renameInPlace(ctx context.Context, tx *sql.Tx, script string) (err error) {
	var legacy int
	if err := tx.QueryRowContext(ctx, `PRAGMA legacy_alter_table`).Scan(&legacy); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `PRAGMA legacy_alter_table=ON`); err != nil {
		return err
	}
	defer func() {
		if _, rerr := tx.ExecContext(context.WithoutCancel(ctx), fmt.Sprintf(`PRAGMA legacy_alter_table=%d`, legacy)); err == nil {
			err = rerr
		}
	}()
	_, err = tx.ExecContext(ctx, script)
	return err
}

// finishStoredFill rebuilds what changed during the fill and moves the
// checkpoint. Queueing a key rebuilds its rows when the turn commits
// (drainSQLiteSearchQueue).
func finishStoredFill(ctx context.Context, db *sql.DB) error {
	ctx, paced := store.PacedSQLiteTurns(ctx)
	for done := false; !done; {
		if err := store.RunChunkTx(ctx, db, func(tx *sql.Tx) error {
			var err error
			done, err = paced(func(ctx context.Context, tx *sql.Tx) (bool, error) {
				const batch = "SELECT kind,key FROM " + fillChanged + " ORDER BY kind,key LIMIT ?"
				limit := store.ChunkRows(ctx, storedLexiconBatch)
				queued, err := tx.ExecContext(ctx, `INSERT INTO catalog_search_pending(kind,key) `+
					`SELECT kind,key FROM (`+batch+`) WHERE true ON CONFLICT(kind,key) DO UPDATE SET key=excluded.key`, limit)
				if err != nil {
					return false, err
				}
				if n, err := queued.RowsAffected(); err != nil || n != 0 {
					_, err := tx.ExecContext(ctx, `DELETE FROM `+fillChanged+` WHERE (kind,key) IN (`+batch+`)`, limit)
					return false, err
				}
				_, err = tx.ExecContext(ctx, `DROP TABLE `+fillChanged+`;
UPDATE catalog_search_lexicon_progress SET last_key=(SELECT COALESCE(MAX(key),0) FROM catalog_titles),pending=0 WHERE id=1`)
				return true, err
			})(ctx, tx)
			return err
		}); err != nil {
			return err
		}
	}
	return nil
}

type searchStatistic struct{ table, index, stat string }

// filledPostingsStatistics is what ANALYZE would say of the new tables, from
// counts the side file already has: rows per gram and per title. A tier holds
// about half of a gram's postings and a rank about a twentieth.
func filledPostingsStatistics(ctx context.Context, side *store.SQLiteSideFile) ([]searchStatistic, error) {
	var postings, grams, titles, spellings, signatures int64
	for query, count := range map[string]*int64{
		`SELECT COALESCE(MAX(rowid),0) FROM postings`:                     &postings,
		`SELECT COALESCE(MAX(rowid),0) FROM frequency`:                    &grams,
		`SELECT COUNT(DISTINCT key) FROM live.catalog_search_lexemes`:     &titles,
		`SELECT COALESCE(MAX(rowid),0) FROM spellings`:                    &spellings,
		`SELECT COUNT(*) FROM (SELECT DISTINCT signature FROM spellings)`: &signatures,
	} {
		if err := side.QueryRow(ctx, query).Scan(count); err != nil {
			return nil, err
		}
	}
	if postings == 0 {
		return nil, nil
	}
	per := func(rows, groups int64) int64 { return int64(math.Ceil(float64(rows) / float64(max(groups, 1)))) }
	gram := per(postings, grams)
	return []searchStatistic{
		{"catalog_search_postings", "sqlite_autoindex_catalog_search_postings_1", fmt.Sprintf("%d %d %d %d 1", postings, gram, max(1, gram/2), max(1, gram/20))},
		{"catalog_search_postings", fillEntry, fmt.Sprintf("%d %d 1", postings, per(postings, titles))},
		{"catalog_search_frequency", "sqlite_autoindex_catalog_search_frequency_1", fmt.Sprintf("%d 1", grams)},
		{"catalog_search_spellings", "sqlite_autoindex_catalog_search_spellings_1", fmt.Sprintf("%d %d 1", spellings, per(spellings, signatures))},
	}, nil
}

func installSearchStatistics(ctx context.Context, tx *sql.Tx, stats []searchStatistic) error {
	var has bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM main.sqlite_schema WHERE name='sqlite_stat1')`).Scan(&has); err != nil || !has {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM sqlite_stat1 WHERE tbl IN ('catalog_search_postings','catalog_search_frequency','catalog_search_spellings',?,?,?)`,
		fillPostings, fillFrequency, fillSpellings); err != nil {
		return err
	}
	for _, s := range stats {
		if _, err := tx.ExecContext(ctx, `INSERT INTO sqlite_stat1(tbl,idx,stat) VALUES(?,?,?)`, s.table, s.index, s.stat); err != nil {
			return err
		}
	}
	return nil
}
