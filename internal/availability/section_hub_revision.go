package availability

import (
	"fmt"
	"strings"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

func init() {
	store.Register("availability_gate", 5, sectionGateRevisionSQL(false))
	store.RegisterDialect("availability_gate", 5, store.Postgres, sectionGateRevisionSQL(true))
}

func sectionGateRevisionSQL(postgres bool) string {
	var sql strings.Builder
	sql.WriteString(`CREATE TABLE availability_section_hub_revision (
		policy TEXT NOT NULL, media TEXT NOT NULL, generation BIGINT NOT NULL, visibility BIGINT NOT NULL,
		PRIMARY KEY(policy,media)
	);`)
	for _, event := range []struct {
		action, row, when string
		loss              int
	}{
		{"INSERT", "NEW", "NEW.closed=0", 0},
		{"DELETE", "OLD", "OLD.closed=0", 1},
		{"UPDATE", "NEW", "NEW.closed=0 AND (OLD.closed<>0 OR OLD.first_playable_at<>NEW.first_playable_at OR OLD.policy<>NEW.policy OR OLD.rating_key<>NEW.rating_key)", 0},
		{"UPDATE", "OLD", "OLD.closed=0 AND (NEW.closed<>0 OR OLD.policy<>NEW.policy OR OLD.rating_key<>NEW.rating_key)", 1},
	} {
		name := "availability_section_hub_" + strings.ToLower(event.action+"_"+event.row)
		movieMin, movieMax := core.MovieKey(0)+1, core.ShowKey(0)+1
		body := fmt.Sprintf(`INSERT INTO availability_section_hub_revision(policy,media,generation,visibility)
			VALUES (%[1]s.policy,CASE WHEN %[1]s.rating_key>=%[2]d AND %[1]s.rating_key<%[3]d THEN 'movie' ELSE 'show' END,1,%[4]d)
			ON CONFLICT(policy,media) DO UPDATE SET generation=availability_section_hub_revision.generation+1,
				visibility=availability_section_hub_revision.visibility+%[4]d;`, event.row, movieMin, movieMax, event.loss)
		if postgres {
			fmt.Fprintf(&sql, "CREATE FUNCTION %s() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN %s RETURN NULL; END; $$;", name, body)
			fmt.Fprintf(&sql, "CREATE TRIGGER %s AFTER %s ON availability_gate FOR EACH ROW WHEN (%s) EXECUTE FUNCTION %s();", name, event.action, event.when, name)
		} else {
			fmt.Fprintf(&sql, "CREATE TRIGGER %s AFTER %s ON availability_gate WHEN %s BEGIN %s END;", name, event.action, event.when, body)
		}
	}
	return sql.String()
}

// SectionHubGatePolicy selects the same published policy as the browse gate.
func (s *Service) SectionHubGatePolicy() string { return s.currentGatePolicy() }
