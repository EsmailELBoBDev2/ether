package catalog

import (
	"context"
	"database/sql"

	"github.com/braedonsaunders/ether/internal/store"
)

const ownerTagCountBackfill = `INSERT INTO catalog_owner_tag_counts(tag,n)
 SELECT ot.tag, COUNT(*) FROM catalog_owner_tags ot JOIN catalog_titles t ON t.key=ot.key GROUP BY ot.tag;`

func init() {
	const component = "catalog_owner_tag_counts"
	store.RegisterAfter(component, "catalog")
	schema := `CREATE TABLE catalog_owner_tag_counts(tag TEXT PRIMARY KEY, n BIGINT NOT NULL);
CREATE INDEX catalog_owner_tag_counts_order ON catalog_owner_tag_counts(n DESC,tag) WHERE n>0;` + ownerTagCountBackfill
	const upsert = ` ON CONFLICT(tag) DO UPDATE SET n=catalog_owner_tag_counts.n+excluded.n;`
	tagDelta := func(row, delta string) string {
		return `INSERT INTO catalog_owner_tag_counts(tag,n) SELECT ` + row + `.tag,` + delta +
			` FROM catalog_titles WHERE key=` + row + `.key` + upsert
	}
	titleDelta := func(row, delta string) string {
		return `INSERT INTO catalog_owner_tag_counts(tag,n) SELECT tag,` + delta +
			` FROM catalog_owner_tags WHERE key=` + row + `.key ORDER BY tag` + upsert
	}
	store.Register(component, 1, schema+`
CREATE TRIGGER catalog_owner_tag_counts_tag_insert AFTER INSERT ON catalog_owner_tags BEGIN `+tagDelta("NEW", "1")+` END;
CREATE TRIGGER catalog_owner_tag_counts_tag_delete AFTER DELETE ON catalog_owner_tags BEGIN `+tagDelta("OLD", "-1")+` END;
CREATE TRIGGER catalog_owner_tag_counts_tag_update AFTER UPDATE ON catalog_owner_tags
 WHEN OLD.key IS NOT NEW.key OR OLD.tag IS NOT NEW.tag
 BEGIN `+tagDelta("OLD", "-1")+tagDelta("NEW", "1")+` END;
CREATE TRIGGER catalog_owner_tag_counts_title_insert AFTER INSERT ON catalog_titles BEGIN `+titleDelta("NEW", "1")+` END;
CREATE TRIGGER catalog_owner_tag_counts_title_delete AFTER DELETE ON catalog_titles BEGIN `+titleDelta("OLD", "-1")+` END;
CREATE TRIGGER catalog_owner_tag_counts_title_update AFTER UPDATE OF key ON catalog_titles
 WHEN OLD.key IS NOT NEW.key BEGIN `+titleDelta("OLD", "-1")+titleDelta("NEW", "1")+` END;`)
	store.RegisterDialect(component, 1, store.Postgres, `LOCK TABLE catalog_titles, catalog_owner_tags IN SHARE ROW EXCLUSIVE MODE;`+schema+`
CREATE FUNCTION catalog_owner_tag_counts_tag() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
 IF TG_OP<>'INSERT' THEN
  PERFORM 1 FROM catalog_titles WHERE key=OLD.key FOR SHARE;
  `+tagDelta("OLD", "-1")+`
 END IF;
 IF TG_OP<>'DELETE' THEN
  PERFORM 1 FROM catalog_titles WHERE key=NEW.key FOR SHARE;
  `+tagDelta("NEW", "1")+`
 END IF;
 RETURN NULL; END $$;
CREATE FUNCTION catalog_owner_tag_counts_title() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
 IF TG_OP<>'INSERT' THEN `+titleDelta("OLD", "-1")+` END IF;
 IF TG_OP<>'DELETE' THEN `+titleDelta("NEW", "1")+` END IF;
 RETURN NULL; END $$;
CREATE TRIGGER catalog_owner_tag_counts_tag AFTER INSERT OR DELETE ON catalog_owner_tags
 FOR EACH ROW EXECUTE FUNCTION catalog_owner_tag_counts_tag();
CREATE TRIGGER catalog_owner_tag_counts_tag_update AFTER UPDATE ON catalog_owner_tags
 FOR EACH ROW WHEN (OLD.key IS DISTINCT FROM NEW.key OR OLD.tag IS DISTINCT FROM NEW.tag)
 EXECUTE FUNCTION catalog_owner_tag_counts_tag();
CREATE TRIGGER catalog_owner_tag_counts_title AFTER INSERT OR DELETE ON catalog_titles
 FOR EACH ROW EXECUTE FUNCTION catalog_owner_tag_counts_title();
CREATE TRIGGER catalog_owner_tag_counts_title_update AFTER UPDATE OF key ON catalog_titles
 FOR EACH ROW WHEN (OLD.key IS DISTINCT FROM NEW.key) EXECUTE FUNCTION catalog_owner_tag_counts_title();`)
	store.RegisterLocalTable("catalog_owner_tag_counts")
	store.RegisterRestore(component, func(context.Context, *sql.Tx) (func(context.Context, *sql.Tx) error, error) {
		return func(ctx context.Context, tx *sql.Tx) error { return rebuildOwnerTagCounts(ctx, tx) }, nil
	}, "catalog_owner_tag_counts")
}

func rebuildOwnerTagCounts(ctx context.Context, db execer) error {
	if _, err := db.ExecContext(ctx, `DELETE FROM catalog_owner_tag_counts`); err != nil {
		return err
	}
	_, err := db.ExecContext(ctx, ownerTagCountBackfill)
	return err
}
