package safety

import (
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

func TestSQLiteShareLabelProbesIgnoreUnrelatedCollections(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "share-labels.db")
	writer, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := writer.ExecContext(ctx, query, args...); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
	exec(`CREATE TABLE collections_specs (id INTEGER PRIMARY KEY, owner_user_id INTEGER NOT NULL, builtin INTEGER NOT NULL, spec_json TEXT NOT NULL);
		CREATE INDEX collections_specs_owner ON collections_specs(owner_user_id);
		CREATE TABLE collections_members (spec_id INTEGER NOT NULL, pos INTEGER NOT NULL, key INTEGER NOT NULL, shared INTEGER NOT NULL, PRIMARY KEY (spec_id,pos));
		CREATE INDEX collections_members_title ON collections_members(key);
		CREATE INDEX collections_members_profile_lookup ON collections_members(spec_id,key,shared);
		CREATE TABLE catalog_owner_tags (key BIGINT NOT NULL, tag TEXT NOT NULL, PRIMARY KEY(key,tag));
		CREATE INDEX catalog_owner_tags_value ON catalog_owner_tags(tag,key);
		INSERT INTO collections_specs VALUES
			(1,0,0,'{"name":" FaMiLy "}'),(2,0,0,'{"name":" ÉVASION "}'),(3,0,0,'{"name":"Hidden"}'),
			(4,0,1,'{"name":"Hidden"}'),(5,7,0,'{"name":"Hidden"}'),(6,0,0,'{"name":"Other"}');
		INSERT INTO collections_members VALUES
			(1,0,10,1),(1,1,22,1),(2,0,11,1),(3,0,12,0),(3,1,21,1),(3,2,17,1),
			(4,0,13,1),(5,0,14,1),(6,0,15,1);
		INSERT INTO catalog_owner_tags VALUES (19,'family'),(20,'hidden'),(23,'family');`)
	filter := compiledFilter{allowLabels: []string{" FAMILY "}, denyLabels: []string{"hidden", " évasion "}}
	cases := []struct {
		facts labelFacts
		pass  bool
	}{
		{labelFacts{10, 0, "Other"}, true},    // shared owner collection allows a movie
		{labelFacts{11, 0, "Family"}, false},  // a folded non-ASCII owner collection denies
		{labelFacts{12, 0, "Family"}, true},   // unshared membership does not deny
		{labelFacts{13, 0, "Family"}, true},   // builtin collection does not deny
		{labelFacts{14, 0, "Family"}, true},   // another viewer's collection does not deny
		{labelFacts{15, 0, "Other"}, false},   // unrelated owner collection does not allow
		{labelFacts{16, 21, "Family"}, false}, // show membership denies its child
		{labelFacts{17, 22, "Other"}, true},   // show membership allows, child membership is ignored
		{labelFacts{18, 23, ""}, true},        // a show tag allows its child
		{labelFacts{19, 0, ""}, true},         // a title tag allows
		{labelFacts{20, 0, "Family"}, false},  // a title tag can still deny
		{labelFacts{24, 0, ""}, false},        // an allow label in use disables the empty-name fallback
	}
	facts := make([]labelFacts, 0, len(cases))
	for _, tc := range cases {
		facts = append(facts, tc.facts)
	}

	store.CaptureStatementArgs(true)
	t.Cleanup(func() { store.CaptureStatementArgs(false) })
	check := func() (scalarSteps, batchSteps int64) {
		t.Helper()
		reader, err := store.OpenSQLitePlanReader(path, 1)
		if err != nil {
			t.Fatal(err)
		}
		defer reader.Close()
		s := Service{db: reader, ownerCollectionLabels: true}
		steps := func(stats *store.QueryStats) int64 {
			t.Helper()
			statements := stats.Statements()
			if len(statements) != 1 || statements[0].Count != 1 || len(statements[0].Args) != 1 {
				t.Fatalf("expected one label query with captured arguments, got %+v", statements)
			}
			statement := statements[0]
			n, err := store.SQLiteStatementSteps(ctx, reader, statement.SQL, statement.Args[0])
			if err != nil || n <= 0 {
				t.Fatalf("measure label query: %d steps, %v", n, err)
			}
			return n
		}
		measured, stats := store.WithQueryStats(ctx)
		batch, err := s.queryLabelDecisions(measured, filter, facts)
		if err != nil || len(batch) != len(facts) {
			t.Fatalf("label batch: %v, %v", batch, err)
		}
		batchSteps = steps(stats)
		for _, tc := range cases {
			measured, stats := store.WithQueryStats(ctx)
			title := core.Title{Key: tc.facts.key, ShowKey: tc.facts.parent, CollectionName: tc.facts.name}
			point := s.taggedLabelPasses(measured, &title, filter)
			if got := batch[tc.facts]; got != tc.pass || point != tc.pass {
				t.Errorf("%+v: batch = %t, point = %t, want %t", tc.facts, got, point, tc.pass)
			}
			scalarSteps += steps(stats)
		}
		return scalarSteps, batchSteps
	}
	grow := func(first, last int64) {
		t.Helper()
		exec(`WITH RECURSIVE ids(id) AS (SELECT ? UNION ALL SELECT id+1 FROM ids WHERE id<?)
			INSERT INTO collections_specs SELECT id,0,0,'{"name":"Unrelated"}' FROM ids`, first, last)
		exec(`INSERT INTO collections_members
			SELECT id,0,id,1 FROM collections_specs WHERE id BETWEEN ? AND ?
			UNION ALL SELECT 1,id,id+10000,1 FROM collections_specs WHERE id BETWEEN ? AND ?`, first, last, first, last)
		exec(`ANALYZE`)
	}
	grow(1000, 1063)
	smallScalar, smallBatch := check()
	grow(1064, 3111)
	largeScalar, largeBatch := check()
	if largeScalar > smallScalar || largeBatch > smallBatch {
		t.Errorf("unrelated collection growth raised SQLite steps: scalar %d to %d, batch %d to %d", smallScalar, largeScalar, smallBatch, largeBatch)
	}

	// A fresh read sees the revoked membership even without the optional index.
	exec(`UPDATE collections_members SET shared=0 WHERE spec_id=1 AND key=10`)
	exec(`DROP INDEX collections_members_title`)
	cases[0].pass = false
	check()
}
