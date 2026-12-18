package state

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/braedonsaunders/ether/internal/store"
)

// Store the exact local calendar boundaries in nanoseconds so both engines
// agree with Go about New Year's Day, including historical offset changes.
func reviewCalendarDDL() string {
	var ddl strings.Builder
	ddl.WriteString("INSERT INTO state_review_calendar(start_at,end_at) VALUES")
	for year := 1678; year < 2262; year++ {
		start := time.Date(year, time.January, 1, 0, 0, 0, 0, time.Local)
		if year > 1678 {
			ddl.WriteByte(',')
		}
		fmt.Fprintf(&ddl, "(%d,%d)", start.UnixNano(), start.AddDate(1, 0, 0).UnixNano())
	}
	ddl.WriteString(";\n")
	return ddl.String()
}

func reviewEventSelect(source string) string {
	entity := "CASE WHEN h.rating_key/1000000000000000=1 THEN h.rating_key ELSE " +
		store.CatalogShowKeySQL("h.rating_key", "a.show_key") + " END"
	return `INSERT INTO state_review_events(history_id,user_id,start_at,entity)
	SELECT h.id,h.user_id,c.start_at,` + entity + `
	FROM (` + source + `) h
	LEFT JOIN catalog_allocated_child a ON a.key=h.rating_key
	JOIN state_review_calendar c ON c.start_at=(
		SELECT start_at FROM state_review_calendar WHERE start_at<=h.viewed_at ORDER BY start_at DESC LIMIT 1
	) AND h.viewed_at<c.end_at
	WHERE h.completed=1 AND (` + entity + `) IS NOT NULL;`
}

func reviewCountsBackfill() string {
	return reviewEventSelect("SELECT id,user_id,rating_key,viewed_at,completed FROM state_history WHERE completed=1") + `
INSERT INTO state_review_entities(user_id,start_at,entity,plays)
 SELECT user_id,start_at,entity,COUNT(*) FROM state_review_events GROUP BY user_id,start_at,entity;
INSERT INTO state_review_counts(user_id,start_at,kind,total)
 SELECT user_id,start_at,entity/1000000000000000,COUNT(*) FROM state_review_entities
 GROUP BY user_id,start_at,entity/1000000000000000;
`
}

func init() {
	const component = "state_review_counts"
	store.RegisterAfter(component, "state", "catalog_identity_ancestry")
	tables := []string{"state_review_events", "state_review_entities", "state_review_counts"}
	store.RegisterLocalTable("state_review_calendar")
	for _, table := range tables {
		store.RegisterLocalTable(table)
		store.RegisterDerivedViewerTable(table, "maintained by completion history and catalogue ancestry triggers")
	}
	store.RegisterRestore(component, func(context.Context, *sql.Tx) (func(context.Context, *sql.Tx) error, error) {
		return func(ctx context.Context, tx *sql.Tx) error {
			// The target's persisted calendar uses its own timezone.
			if store.RestoreDialect(ctx) == store.Postgres {
				var statements []string
				for _, query := range strings.Split(reviewCountsBackfill(), ";") {
					if strings.TrimSpace(query) != "" {
						statements = append(statements, query)
					}
				}
				return store.RebuildPostgresRestoreTables(ctx, tx, tables, statements...)
			}
			backfill := reviewEventSelect("SELECT id,user_id,rating_key,viewed_at,completed FROM state_history WHERE completed=1")
			for _, query := range strings.Split(backfill, ";") {
				if strings.TrimSpace(query) != "" {
					if _, err := tx.ExecContext(ctx, query); err != nil {
						return err
					}
				}
			}
			return nil
		}, nil
	}, tables...)

	schema := `
CREATE TABLE state_review_calendar(start_at BIGINT PRIMARY KEY,end_at BIGINT NOT NULL);
CREATE TABLE state_review_events(history_id BIGINT PRIMARY KEY,user_id BIGINT NOT NULL,start_at BIGINT NOT NULL,entity BIGINT NOT NULL);
CREATE TABLE state_review_entities(user_id BIGINT NOT NULL,start_at BIGINT NOT NULL,entity BIGINT NOT NULL,plays BIGINT NOT NULL,
 PRIMARY KEY(user_id,start_at,entity));
CREATE TABLE state_review_counts(user_id BIGINT NOT NULL,start_at BIGINT NOT NULL,kind BIGINT NOT NULL,total BIGINT NOT NULL,
 PRIMARY KEY(user_id,start_at,kind));
` + reviewCalendarDDL() + reviewCountsBackfill()
	add := `
 INSERT INTO state_review_entities VALUES(new.user_id,new.start_at,new.entity,1)
 ON CONFLICT(user_id,start_at,entity) DO UPDATE SET plays=state_review_entities.plays+1;
 INSERT INTO state_review_counts
 SELECT new.user_id,new.start_at,new.entity/1000000000000000,1
 FROM state_review_entities WHERE user_id=new.user_id AND start_at=new.start_at AND entity=new.entity AND plays=1
 ON CONFLICT(user_id,start_at,kind) DO UPDATE SET total=state_review_counts.total+1;
`
	remove := `
 UPDATE state_review_entities SET plays=plays-1 WHERE user_id=old.user_id AND start_at=old.start_at AND entity=old.entity;
 UPDATE state_review_counts SET total=total-1 WHERE user_id=old.user_id AND start_at=old.start_at
  AND kind=old.entity/1000000000000000 AND EXISTS(
   SELECT 1 FROM state_review_entities WHERE user_id=old.user_id AND start_at=old.start_at AND entity=old.entity AND plays=0
 );
 DELETE FROM state_review_entities WHERE user_id=old.user_id AND start_at=old.start_at AND entity=old.entity AND plays=0;
`
	addHistory := reviewEventSelect("SELECT new.id AS id,new.user_id AS user_id,new.rating_key AS rating_key,new.viewed_at AS viewed_at,new.completed AS completed")
	removeHistory := "DELETE FROM state_review_events WHERE history_id=old.id;"
	replaceAncestry := func(row string) string {
		source := "SELECT id,user_id,rating_key,viewed_at,completed FROM state_history WHERE rating_key=" + row + ".key AND completed=1"
		return "DELETE FROM state_review_events WHERE history_id IN (SELECT id FROM state_history WHERE rating_key=" + row + ".key AND completed=1);" +
			reviewEventSelect(source)
	}
	store.Register(component, 1, schema+`
CREATE TRIGGER state_review_event_add AFTER INSERT ON state_review_events BEGIN `+add+` END;
CREATE TRIGGER state_review_event_remove AFTER DELETE ON state_review_events BEGIN `+remove+` END;
CREATE TRIGGER state_review_history_add AFTER INSERT ON state_history WHEN new.completed=1 BEGIN `+addHistory+` END;
CREATE TRIGGER state_review_history_remove AFTER DELETE ON state_history WHEN old.completed=1 BEGIN `+removeHistory+` END;
CREATE TRIGGER state_review_history_update AFTER UPDATE OF completed,rating_key,user_id,viewed_at ON state_history
 WHEN old.completed=1 OR new.completed=1 BEGIN `+removeHistory+addHistory+` END;
CREATE TRIGGER state_review_ancestry_add AFTER INSERT ON catalog_allocated_child BEGIN `+replaceAncestry("new")+` END;
CREATE TRIGGER state_review_ancestry_remove AFTER DELETE ON catalog_allocated_child BEGIN `+replaceAncestry("old")+` END;
CREATE TRIGGER state_review_ancestry_update AFTER UPDATE OF show_key ON catalog_allocated_child
 WHEN old.show_key<>new.show_key BEGIN `+replaceAncestry("new")+` END;
`)
	store.RegisterDialect(component, 1, store.Postgres, "LOCK TABLE state_history, catalog_allocated_child IN SHARE ROW EXCLUSIVE MODE;"+schema+`
CREATE FUNCTION state_review_event_change() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF TG_OP='DELETE' THEN `+remove+` ELSE `+add+` END IF;
 RETURN NULL;
END $$;
CREATE TRIGGER state_review_event_change AFTER INSERT OR DELETE ON state_review_events FOR EACH ROW EXECUTE FUNCTION state_review_event_change();
CREATE FUNCTION state_review_history_change() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF TG_OP<>'INSERT' AND old.completed=1 THEN `+removeHistory+` END IF;
 IF TG_OP<>'DELETE' AND new.completed=1 THEN `+addHistory+` END IF;
 RETURN NULL;
END $$;
CREATE TRIGGER state_review_history_change AFTER INSERT OR DELETE OR UPDATE OF completed,rating_key,user_id,viewed_at ON state_history
 FOR EACH ROW EXECUTE FUNCTION state_review_history_change();
CREATE FUNCTION state_review_ancestry_change() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF TG_OP='DELETE' THEN `+replaceAncestry("old")+`
 ELSIF TG_OP='INSERT' OR old.show_key<>new.show_key THEN `+replaceAncestry("new")+` END IF;
 RETURN NULL;
END $$;
CREATE TRIGGER state_review_ancestry_change AFTER INSERT OR DELETE OR UPDATE OF show_key ON catalog_allocated_child
 FOR EACH ROW EXECUTE FUNCTION state_review_ancestry_change();
`)
}
