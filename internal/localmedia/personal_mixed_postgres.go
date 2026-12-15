package localmedia

import (
	"fmt"

	"github.com/braedonsaunders/ether/internal/store"
)

func postgresMixedMembershipSchema() string {
	const changedMembers = "SELECT source_id,key FROM %s EXCEPT SELECT source_id,key FROM %s"
	joined := "(" + fmt.Sprintf(changedMembers, "new_members", "old_members") + ")"
	left := "(" + fmt.Sprintf(changedMembers, "old_members", "new_members") + ")"
	remove := func(members string) string {
		// CASE keeps non-local sources out of the cast regardless of join order.
		return `DELETE FROM local_personal_rank_rows WHERE ctid=ANY(ARRAY(
			SELECT r.ctid FROM ` + members + ` m CROSS JOIN LATERAL (
				SELECT ctid FROM local_personal_rank_rows WHERE kind IN (3,4) AND entry_id=m.key AND library_id=
					CASE WHEN m.source_id LIKE 'local:%' THEN CAST(substr(m.source_id,7) AS BIGINT) END OFFSET 0
			) r
		));`
	}
	add := func(members string) string { return mixedRankRows(store.Postgres, members, "", 0) }

	return `
		DROP TRIGGER libraries_catalogue_members_local_mixed ON libraries_catalogue_members;
		DROP FUNCTION libraries_catalogue_members_local_mixed();
		DROP TRIGGER libraries_catalogue_members_local_mixed_delete ON libraries_catalogue_members;
		DROP FUNCTION libraries_catalogue_members_local_mixed_delete();
	` + postgresMixedStatementTrigger(catalogueMembersTable, "INSERT", "local_mixed", "NEW TABLE AS new_members", add("new_members")) +
		postgresMixedStatementTrigger(catalogueMembersTable, "DELETE", "local_mixed_delete", "OLD TABLE AS old_members", remove("old_members")) +
		postgresMixedStatementTrigger(catalogueMembersTable, "UPDATE", "local_mixed_update", "OLD TABLE AS old_members NEW TABLE AS new_members",
			// The added-time maintenance also writes this table. A date-only
			// update needs no projection changes.
			"IF NOT EXISTS ("+fmt.Sprintf(changedMembers, "new_members", "old_members")+") THEN RETURN NULL; END IF;"+
				remove(left)+add(joined)) +
		postgresMixedRankSchema()
}

func postgresMixedStatementTrigger(table, event, suffix, references, body string) string {
	return fmt.Sprintf(`
		CREATE FUNCTION %[1]s() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN %[5]s RETURN NULL; END; $$;
		CREATE TRIGGER %[1]s AFTER %[2]s ON %[3]s REFERENCING %[4]s
		FOR EACH STATEMENT EXECUTE FUNCTION %[1]s();`, table+"_"+suffix, event, table, references, body)
}

func postgresMixedRankSchema() string {
	// Mixed title orderings have no per-viewer tallies. Their count trees can
	// accumulate a whole statement's changes before updating each prefix.
	const replaceRowTriggers = `
		DROP TRIGGER local_personal_rank_rows_add_rank ON local_personal_rank_rows;
		CREATE TRIGGER local_personal_rank_rows_add_rank AFTER INSERT ON local_personal_rank_rows
		FOR EACH ROW WHEN (NEW.ranked=0 AND (NEW.kind NOT IN (3,4) OR NEW.ordering<>2))
		EXECUTE FUNCTION local_personal_rank_rows_add_rank();
		DROP TRIGGER local_personal_rank_rows_remove_rank ON local_personal_rank_rows;
		CREATE TRIGGER local_personal_rank_rows_remove_rank AFTER DELETE ON local_personal_rank_rows
		FOR EACH ROW WHEN (OLD.ranked=1 AND (OLD.kind NOT IN (3,4) OR OLD.ordering<>2)
			AND (current_setting('` + personalBatchSetting + `',true) IS DISTINCT FROM 'on' OR OLD.kind>1))
		EXECUTE FUNCTION local_personal_rank_rows_remove_rank();
	`
	const pending = "SELECT * FROM new_ranks WHERE kind IN (3,4) AND ordering=2 AND ranked=0"
	const removed = "SELECT * FROM old_ranks WHERE kind IN (3,4) AND ordering=2 AND ranked=1"
	groupKeys := func(rows string) string {
		return "SELECT DISTINCT " + rankGroupColumns + " FROM (" + rows + ") ranks"
	}
	// Take the same root row locks as the scalar rank triggers. Acquire
	// groups in order and walk their trees in a separate SQL command so the
	// paths see any splits committed by a writer we waited for.
	insert := `
		IF NOT EXISTS (` + pending + `) THEN RETURN NULL; END IF;
		INSERT INTO local_personal_rank_counts(` + rankGroupColumns + `,prefix,parent,total,split)
		SELECT g.*,'','~',0,0 FROM (` + groupKeys(pending) + `) g ORDER BY ` + rankGroupColumns + `
		ON CONFLICT(` + rankGroupColumns + `,prefix) DO UPDATE SET total=local_personal_rank_counts.total;
		UPDATE local_personal_rank_rows SET ranked=1 WHERE ctid=ANY(ARRAY(
			SELECT r.ctid FROM (` + pending + `) n CROSS JOIN LATERAL (
				SELECT r.ctid FROM local_personal_rank_rows r
				WHERE ` + personalRankGroup("r", "n") + ` AND r.sort_key=n.sort_key OFFSET 0
			) r
		));
	` + postgresMixedRankPaths(pending) + `
		INSERT INTO local_personal_rank_counts(` + rankGroupColumns + `,prefix,parent,total,split)
		SELECT d.*,0 FROM delta d
		ON CONFLICT(` + rankGroupColumns + `,prefix)
		DO UPDATE SET total=local_personal_rank_counts.total+excluded.total;
	`
	remove := `
		IF NOT EXISTS (` + removed + `) THEN RETURN NULL; END IF;
		PERFORM c.library_id FROM local_personal_rank_counts c JOIN (` + groupKeys(removed) + `) g
		ON ` + personalRankGroup("c", "g") + ` AND c.prefix=''
		ORDER BY c.library_id,c.scope,c.kind,c.coverage,c.ordering FOR UPDATE OF c;
	` + postgresMixedRankPaths(removed) + `
		UPDATE local_personal_rank_counts c SET total=c.total-d.total FROM delta d
		WHERE ` + personalRankGroup("c", "d") + ` AND c.prefix=d.prefix;
		DELETE FROM local_personal_rank_counts c USING (` + groupKeys(removed) + `) g
		WHERE ` + personalRankGroup("c", "g") + ` AND c.total=0;
	`
	// A previously empty child can cross the split threshold in a single
	// INSERT. The existing split trigger already handles growing children.
	split := fmt.Sprintf(`
		CREATE TRIGGER local_personal_rank_counts_mixed_insert_split AFTER INSERT ON local_personal_rank_counts
		FOR EACH ROW WHEN (NEW.kind IN (3,4) AND NEW.ordering=2 AND NEW.total>%d AND NEW.split=0)
		EXECUTE FUNCTION local_personal_rank_counts_split();`, personalRankSpan)
	return replaceRowTriggers + split +
		postgresMixedStatementTrigger(personalRankRows, "INSERT", "mixed_rank", "NEW TABLE AS new_ranks", insert) +
		postgresMixedStatementTrigger(personalRankRows, "DELETE", "mixed_unrank", "OLD TABLE AS old_ranks", remove)
}

func postgresMixedRankPaths(rows string) string {
	return `
		WITH RECURSIVE path(` + rankGroupColumns + `,sort_key,prefix,parent) AS (
			SELECT ` + rankGroupColumns + `,sort_key,CAST('' AS TEXT) COLLATE "C",CAST('~' AS TEXT) COLLATE "C"
			FROM (` + rows + `) ranks
			UNION ALL
			SELECT p.library_id,p.scope,p.kind,p.coverage,p.ordering,p.sort_key,
				substr(p.sort_key,1,length(p.prefix)+1),p.prefix
			FROM path p WHERE EXISTS (
				SELECT 1 FROM local_personal_rank_counts c
				WHERE ` + personalRankGroup("c", "p") + ` AND c.prefix=p.prefix AND c.split=1 OFFSET 0
			)
		), delta AS (
			SELECT ` + rankGroupColumns + `,prefix,parent,COUNT(*) AS total FROM path
			GROUP BY ` + rankGroupColumns + `,prefix,parent
		)
	`
}
