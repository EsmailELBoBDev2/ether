package catalog

import (
	"context"
	"database/sql"
	"errors"
	"strconv"

	"github.com/braedonsaunders/ether/internal/store"
)

const unratedChild = "type IN ('season','episode') AND content_rating='' AND enforcement_rating=''"
const inheritRank = "(SELECT p.content_rating_rank FROM catalog_titles p WHERE p.key=catalog_titles.show_key AND p.type='show')"

// The providers copy the series certificate into their converted children.
// Advance those copies when all five facts match the previous parent.
// Keep independently rated and owner-edited children.
const inheritedParentRatingUpdate = `
UPDATE catalog_titles SET content_rating=NEW.content_rating,content_rating_rank=NEW.content_rating_rank,
 content_rating_source=NEW.content_rating_source,enforcement_rating=NEW.enforcement_rating,certifications=NEW.certifications
 WHERE show_key=NEW.key AND type IN ('season','episode') AND manual_type=''
 AND (OLD.content_rating<>'' OR OLD.enforcement_rating<>'')
 AND content_rating=OLD.content_rating AND content_rating_rank=OLD.content_rating_rank
 AND content_rating_source=OLD.content_rating_source AND enforcement_rating=OLD.enforcement_rating AND certifications=OLD.certifications
 AND NOT EXISTS (SELECT 1 FROM catalog_title_overrides o WHERE o.key=catalog_titles.key AND o.field='contentRating');`

const parentRatingCols = "content_rating,content_rating_rank,content_rating_source,enforcement_rating,certifications"
const parentRatingChanged = `OLD.content_rating IS DISTINCT FROM NEW.content_rating
 OR OLD.content_rating_rank IS DISTINCT FROM NEW.content_rating_rank
 OR OLD.content_rating_source IS DISTINCT FROM NEW.content_rating_source
 OR OLD.enforcement_rating IS DISTINCT FROM NEW.enforcement_rating OR OLD.certifications IS DISTINCT FROM NEW.certifications`

func init() {
	const component = "catalog_child_rating_projection"
	store.RegisterAfter(component, "catalog")
	store.Register(component, 1, sqliteChildRatingTriggers())
	store.RegisterDialect(component, 1, store.Postgres, postgresChildRatingTriggers())
	store.Register(component, 2, "")
	store.RegisterSQLiteApply(component, 2, migrateChildRatingsTx)
	store.RegisterPostgresChunks(component, 2, migrateChildRatingChunk)
	store.RegisterRestore(component, func(context.Context, *sql.Tx) (func(context.Context, *sql.Tx) error, error) {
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
 WHERE key=NEW.key AND content_rating_rank IS NOT COALESCE(` + inheritRank + `,0);`
	parent := `UPDATE catalog_titles SET content_rating_rank=NEW.content_rating_rank
 WHERE show_key=NEW.key AND ` + unratedChild + ` AND content_rating_rank IS NOT NEW.content_rating_rank;`
	const childWhen = "NEW.type IN ('season','episode') AND NEW.content_rating='' AND NEW.enforcement_rating=''"
	return `
CREATE TRIGGER catalog_child_rating_insert AFTER INSERT ON catalog_titles
 WHEN ` + childWhen + ` BEGIN ` + child + ` END;
CREATE TRIGGER catalog_child_rating_update AFTER UPDATE OF type,show_key,content_rating,enforcement_rating,content_rating_rank ON catalog_titles
 WHEN ` + childWhen + ` BEGIN ` + child + ` END;
CREATE TRIGGER catalog_parent_rating_insert AFTER INSERT ON catalog_titles
 WHEN NEW.type='show' AND NEW.content_rating_rank<>0 BEGIN ` + parent + ` END;
CREATE TRIGGER catalog_parent_rating_update AFTER UPDATE OF ` + parentRatingCols + ` ON catalog_titles
 WHEN NEW.type='show' AND (` + parentRatingChanged + `) BEGIN ` + inheritedParentRatingUpdate + parent + ` END;`
}

func postgresChildRatingTriggers() string {
	return `
CREATE FUNCTION catalog_set_child_rating_rank() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 NEW.content_rating_rank := COALESCE((SELECT p.content_rating_rank FROM catalog_titles p WHERE p.key=NEW.show_key AND p.type='show'),0);
 RETURN NEW;
END $$;
CREATE TRIGGER catalog_child_rating_write BEFORE INSERT OR UPDATE OF type,show_key,content_rating,enforcement_rating,content_rating_rank ON catalog_titles
 FOR EACH ROW WHEN (NEW.type IN ('season','episode') AND NEW.content_rating='' AND NEW.enforcement_rating='')
 EXECUTE FUNCTION catalog_set_child_rating_rank();
CREATE FUNCTION catalog_refresh_child_rating_rank() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF TG_OP='UPDATE' THEN
  IF NOT (` + parentRatingChanged + `) THEN RETURN NULL; END IF;
  ` + inheritedParentRatingUpdate + `
 ELSIF NEW.content_rating_rank=0 THEN RETURN NULL;
 END IF;
 UPDATE catalog_titles SET content_rating_rank=NEW.content_rating_rank
 WHERE show_key=NEW.key AND ` + unratedChild + ` AND content_rating_rank IS DISTINCT FROM NEW.content_rating_rank;
 RETURN NULL;
END $$;
CREATE TRIGGER catalog_parent_rating_write AFTER INSERT OR UPDATE OF ` + parentRatingCols + ` ON catalog_titles
 FOR EACH ROW WHEN (NEW.type='show') EXECUTE FUNCTION catalog_refresh_child_rating_rank();`
}

// Both dialects use bounded keysets. SQLite commits the registered migration
// atomically. PostgreSQL records each committed cursor in schema_migration_progress.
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
 FROM catalog_titles`+where+` ORDER BY key LIMIT 500`, after...)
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
		if rankVersion != ratingLevels {
			_, err = tx.ExecContext(ctx, `INSERT INTO catalog_meta(k,v) VALUES(?,?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`, ratingRankedKey, ratingLevels)
		}
		return cursor, err == nil, err
	}
	for _, row := range page {
		if (row.kind == "season" || row.kind == "episode") && row.display == "" && row.enforcement == "" {
			_, err = tx.ExecContext(ctx, `UPDATE catalog_titles SET content_rating_rank=COALESCE(`+inheritRank+`,0)
 WHERE key=? AND `+unratedChild+` AND content_rating_rank IS DISTINCT FROM COALESCE(`+inheritRank+`,0)`, row.key)
		} else if rank := titleRatingRank(row.display, row.enforcement); rankVersion != ratingLevels && rank != row.rank {
			_, err = tx.ExecContext(ctx, `UPDATE catalog_titles SET content_rating_rank=?
 WHERE key=? AND content_rating=? AND enforcement_rating=? AND content_rating_rank<>?`,
				rank, row.key, row.display, row.enforcement, rank)
		}
		if err != nil {
			return cursor, false, err
		}
	}
	return strconv.FormatInt(page[len(page)-1].key, 10), false, nil
}
