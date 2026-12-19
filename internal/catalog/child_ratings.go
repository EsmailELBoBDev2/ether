package catalog

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"

	"github.com/braedonsaunders/ether/internal/store"
)

const unratedChild = "type IN ('season','episode') AND content_rating='' AND enforcement_rating='' AND content_rating_source<>'manual'"
const noChildRatingOverride = "NOT EXISTS (SELECT 1 FROM catalog_title_overrides o WHERE o.key=catalog_titles.key AND o.field='contentRating')"
const inheritRank = "(SELECT p.content_rating_rank FROM catalog_titles p WHERE p.key=catalog_titles.show_key AND p.type='show')"

// The providers copy the series certificate into their converted children.
// Advance those copies when all five facts match the previous parent.
// Keep independently rated and owner-edited children.
const copiedParentRating = `show_key=OLD.key AND type IN ('season','episode') AND manual_type=''
 AND content_rating_source<>'manual'
 AND (OLD.content_rating<>'' OR OLD.enforcement_rating<>'')
 AND content_rating=OLD.content_rating AND content_rating_rank=OLD.content_rating_rank
 AND content_rating_source=OLD.content_rating_source AND enforcement_rating=OLD.enforcement_rating AND certifications=OLD.certifications
 AND ` + noChildRatingOverride

const inheritedParentRatingUpdate = `
UPDATE catalog_titles SET content_rating=NEW.content_rating,content_rating_rank=NEW.content_rating_rank,
 content_rating_source=NEW.content_rating_source,enforcement_rating=NEW.enforcement_rating,certifications=NEW.certifications
 WHERE ` + copiedParentRating + `;`

const clearDeletedParentRating = `
UPDATE catalog_titles SET content_rating_rank=0
 WHERE show_key=OLD.key AND ` + unratedChild + ` AND ` + noChildRatingOverride + ` AND content_rating_rank<>0;
UPDATE catalog_titles SET content_rating='',content_rating_rank=0,content_rating_source='',enforcement_rating='',certifications=''
 WHERE ` + copiedParentRating + `;`

const parentRatingCols = "content_rating,content_rating_rank,content_rating_source,enforcement_rating,certifications"
const parentRatingChanged = `OLD.content_rating IS DISTINCT FROM NEW.content_rating
 OR OLD.content_rating_rank IS DISTINCT FROM NEW.content_rating_rank
 OR OLD.content_rating_source IS DISTINCT FROM NEW.content_rating_source
 OR OLD.enforcement_rating IS DISTINCT FROM NEW.enforcement_rating OR OLD.certifications IS DISTINCT FROM NEW.certifications`

const (
	childRatingComponent = "catalog_child_rating_projection"
	childRatingVersion   = 1
)

// Projection version 1 installed the triggers and backfilled the then-current
// scale (3). Record that scale separately, and index ranks that prove the
// stored data has since drifted (for example after a rollback).
const (
	ratingScaleComponent    = "catalog_rating_rank_scale"
	ratingScaleV3           = 3
	ratingScaleV3Drift      = "content_rating_rank < 0 OR content_rating_rank > 6"
	ratingScaleV3DriftIndex = "catalog_titles_rating_scale_3_drift"
)

func init() {
	store.RegisterAfter(childRatingComponent, "catalog")
	store.Register(childRatingComponent, childRatingVersion, "")
	store.RegisterAfterVersion(ratingScaleComponent, ratingScaleV3, childRatingComponent, childRatingVersion)
	store.Register(ratingScaleComponent, ratingScaleV3, `CREATE INDEX IF NOT EXISTS `+ratingScaleV3DriftIndex+
		` ON catalog_titles(key) WHERE `+ratingScaleV3Drift)
	registerChunks := func(pg bool) func(context.Context, *sql.Tx, string) (string, bool, error) {
		return func(ctx context.Context, tx *sql.Tx, cursor string) (string, bool, error) {
			if cursor == "" {
				ddl := sqliteChildRatingTriggers()
				if pg {
					ddl = postgresChildRatingTriggers()
				}
				_, err := tx.ExecContext(ctx, ddl)
				return "start", false, err
			}
			if cursor == "start" {
				cursor = ""
			}
			return migrateChildRatingChunk(ctx, tx, cursor)
		}
	}
	store.RegisterSQLiteChunks(childRatingComponent, childRatingVersion, registerChunks(false))
	store.RegisterPostgresChunks(childRatingComponent, childRatingVersion, registerChunks(true))
	store.RegisterRestore(childRatingComponent, func(context.Context, *sql.Tx) (func(context.Context, *sql.Tx) error, error) {
		return migrateChildRatingsTx, nil
	})
}

func migrateChildRatingsTx(ctx context.Context, tx *sql.Tx) error {
	for cursor := ""; ; {
		next, done, err := migrateChildRatingChunk(ctx, tx, cursor)
		if err != nil || done {
			return err
		}
		cursor = next
	}
}

func sqliteChildRatingTriggers() string {
	child := `UPDATE catalog_titles SET content_rating_rank=COALESCE(` + inheritRank + `,0)
 WHERE key=NEW.key AND ` + noChildRatingOverride + ` AND content_rating_rank IS NOT COALESCE(` + inheritRank + `,0);`
	parent := `UPDATE catalog_titles SET content_rating_rank=NEW.content_rating_rank
 WHERE show_key=NEW.key AND ` + unratedChild + ` AND ` + noChildRatingOverride + ` AND content_rating_rank IS NOT NEW.content_rating_rank;`
	const childWhen = "NEW.type IN ('season','episode') AND NEW.content_rating='' AND NEW.enforcement_rating='' AND NEW.content_rating_source<>'manual'"
	return `
DROP TRIGGER IF EXISTS catalog_child_rating_insert;
DROP TRIGGER IF EXISTS catalog_child_rating_update;
DROP TRIGGER IF EXISTS catalog_parent_rating_insert;
DROP TRIGGER IF EXISTS catalog_parent_rating_update;
DROP TRIGGER IF EXISTS catalog_parent_rating_delete;
CREATE TRIGGER catalog_child_rating_insert AFTER INSERT ON catalog_titles
 WHEN ` + childWhen + ` BEGIN ` + child + ` END;
CREATE TRIGGER catalog_child_rating_update AFTER UPDATE OF type,show_key,content_rating,enforcement_rating,content_rating_source,content_rating_rank ON catalog_titles
 WHEN ` + childWhen + ` BEGIN ` + child + ` END;
CREATE TRIGGER catalog_parent_rating_insert AFTER INSERT ON catalog_titles
 WHEN NEW.type='show' AND NEW.content_rating_rank<>0 BEGIN ` + parent + ` END;
CREATE TRIGGER catalog_parent_rating_update AFTER UPDATE OF ` + parentRatingCols + ` ON catalog_titles
 WHEN NEW.type='show' AND (` + parentRatingChanged + `) BEGIN ` + inheritedParentRatingUpdate + parent + ` END;
CREATE TRIGGER catalog_parent_rating_delete AFTER DELETE ON catalog_titles WHEN OLD.type='show' BEGIN ` + clearDeletedParentRating + ` END;`
}

func postgresChildRatingTriggers() string {
	return `
DROP TRIGGER IF EXISTS catalog_child_rating_write ON catalog_titles;
DROP TRIGGER IF EXISTS catalog_parent_rating_write ON catalog_titles;
DROP TRIGGER IF EXISTS catalog_parent_rating_delete ON catalog_titles;
CREATE OR REPLACE FUNCTION catalog_set_child_rating_rank() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF EXISTS (SELECT 1 FROM catalog_title_overrides o WHERE o.key=NEW.key AND o.field='contentRating') THEN RETURN NEW; END IF;
 NEW.content_rating_rank := COALESCE((SELECT p.content_rating_rank FROM catalog_titles p WHERE p.key=NEW.show_key AND p.type='show'),0);
 RETURN NEW;
END $$;
CREATE TRIGGER catalog_child_rating_write BEFORE INSERT OR UPDATE OF type,show_key,content_rating,enforcement_rating,content_rating_source,content_rating_rank ON catalog_titles
 FOR EACH ROW WHEN (NEW.type IN ('season','episode') AND NEW.content_rating='' AND NEW.enforcement_rating='' AND NEW.content_rating_source<>'manual')
 EXECUTE FUNCTION catalog_set_child_rating_rank();
CREATE OR REPLACE FUNCTION catalog_refresh_child_rating_rank() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF TG_OP='DELETE' THEN
  ` + clearDeletedParentRating + `
  RETURN NULL;
 ELSIF TG_OP='UPDATE' THEN
  IF NOT (` + parentRatingChanged + `) THEN RETURN NULL; END IF;
  ` + inheritedParentRatingUpdate + `
 ELSIF NEW.content_rating_rank=0 THEN RETURN NULL;
 END IF;
 UPDATE catalog_titles SET content_rating_rank=NEW.content_rating_rank
 WHERE show_key=NEW.key AND ` + unratedChild + ` AND ` + noChildRatingOverride + ` AND content_rating_rank IS DISTINCT FROM NEW.content_rating_rank;
 RETURN NULL;
END $$;
CREATE TRIGGER catalog_parent_rating_write AFTER INSERT OR UPDATE OF ` + parentRatingCols + ` ON catalog_titles
 FOR EACH ROW WHEN (NEW.type='show') EXECUTE FUNCTION catalog_refresh_child_rating_rank();
CREATE TRIGGER catalog_parent_rating_delete AFTER DELETE ON catalog_titles
 FOR EACH ROW WHEN (OLD.type='show') EXECUTE FUNCTION catalog_refresh_child_rating_rank();`
}

// Both engines commit each bounded keyset and its migration cursor together.
func migrateChildRatingChunk(ctx context.Context, tx *sql.Tx, cursor string) (string, bool, error) {
	var rankVersion string
	if err := tx.QueryRowContext(ctx, `SELECT v FROM catalog_meta WHERE k=?`, ratingRankedKey).Scan(&rankVersion); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return cursor, false, err
	}
	var after []any
	where := ""
	if cursor != "" {
		key, err := strconv.ParseInt(cursor, 10, 64)
		if err != nil {
			return cursor, false, err
		}
		where = " WHERE key>?"
		after = append(after, key)
	}
	rows, err := tx.QueryContext(ctx, `SELECT key,type,content_rating,enforcement_rating,content_rating_rank
 FROM catalog_titles`+where+` ORDER BY key LIMIT ?`, append(after, ratingRankBatchSize)...)
	if err != nil {
		return cursor, false, err
	}
	type titleRank struct {
		key                        int64
		kind, display, enforcement string
		rank                       int
	}
	var page []titleRank
	for rows.Next() {
		var row titleRank
		if err := rows.Scan(&row.key, &row.kind, &row.display, &row.enforcement, &row.rank); err != nil {
			rows.Close()
			return cursor, false, err
		}
		page = append(page, row)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return cursor, false, err
	}
	if len(page) == 0 {
		// The migration receipt records completion. Update a marker left by
		// an older binary for rollback compatibility, but never seed one.
		if rankVersion != ratingLevels {
			_, err = tx.ExecContext(ctx, `UPDATE catalog_meta SET v=? WHERE k=?`, ratingLevels, ratingRankedKey)
		}
		return cursor, err == nil, err
	}
	var values []string
	var args []any
	for _, row := range page {
		if (row.kind == "season" || row.kind == "episode") && row.display == "" && row.enforcement == "" {
			values = append(values, "(CAST(? AS BIGINT),CAST(? AS TEXT),CAST(? AS TEXT),CAST(? AS INTEGER),1)")
			args = append(args, row.key, row.display, row.enforcement, 0)
		} else if rank := titleRatingRank(row.display, row.enforcement); rankVersion != ratingLevels && rank != row.rank {
			values = append(values, "(CAST(? AS BIGINT),CAST(? AS TEXT),CAST(? AS TEXT),CAST(? AS INTEGER),0)")
			args = append(args, row.key, row.display, row.enforcement, rank)
		}
	}
	if len(values) > 0 {
		const target = "CASE WHEN page.inherit=0 THEN page.rank WHEN " + unratedChild + " AND " + noChildRatingOverride +
			" THEN COALESCE(" + inheritRank + ",0) ELSE 0 END"
		if _, err := tx.ExecContext(ctx, `WITH page(key,display,enforcement,rank,inherit) AS (VALUES `+strings.Join(values, ",")+`)
 UPDATE catalog_titles SET content_rating_rank=`+target+`
 FROM page WHERE catalog_titles.key=page.key AND content_rating=page.display AND enforcement_rating=page.enforcement
 AND content_rating_rank IS DISTINCT FROM `+target, args...); err != nil {
			return cursor, false, err
		}
	}
	return strconv.FormatInt(page[len(page)-1].key, 10), false, nil
}
