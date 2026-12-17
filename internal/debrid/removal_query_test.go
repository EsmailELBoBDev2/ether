package debrid

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/braedonsaunders/ether/internal/store"
)

// The check for other claims looks up the item and the hash through their
// indexes, on SQLite and PostgreSQL: with many claims on one account the
// plan searches one index on the item's kind and id and one on the hash,
// never every claim of the account. Planner text is not compared beyond
// the columns each search is bounded by.
func TestRemovalOtherClaimsQueryUsesIndexes(t *testing.T) {
	db := store.OpenTest(t)
	ctx := t.Context()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 3000 {
		account := "fp-x"
		if i%10 == 0 {
			account = "fp-other"
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO debrid_claims (claim_id, provider_id, provider_kind, account_fp, info_hash, install_id, purpose, state, sent_at, item_id, item_kind)
VALUES (?, 'rd', 'realdebrid', ?, ?, 'i', 'trial', 'acked', ?, ?, 'torrent')`, fmt.Sprintf("c%d", i), account, fmt.Sprintf("%040x", i), int64(i), fmt.Sprintf("i%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	query, args := othersCommittedQuery, othersCommittedArgs("fp-x", "c1", itemTorrent, "i5", testHash, 1500)
	// Without planner statistics (a database nobody analyzed) and with.
	for _, analyzed := range []bool{false, true} {
		if analyzed {
			if _, err := db.ExecContext(ctx, `ANALYZE debrid_claims`); err != nil {
				t.Fatal(err)
			}
		}
		var searches []string
		switch store.DialectOf(db) {
		case store.Postgres:
			searches = postgresIndexSearches(t, db, query, args)
		default:
			searches = sqliteIndexSearches(t, db, query, args)
		}
		// The item's search must name its kind as well: an index search
		// bounded by the account alone reads every claim of the account.
		var item, hash bool
		for _, s := range searches {
			s = strings.ReplaceAll(s, " ", "")
			item = item || strings.Contains(s, "item_kind=") && strings.Contains(s, "item_id=")
			hash = hash || strings.Contains(s, "info_hash=")
		}
		if !item || !hash {
			t.Fatalf("analyzed %v: index searches %q, want one on the item's kind and id and one on the hash", analyzed, searches)
		}
	}
}

// sqliteIndexSearches returns the plan's index searches of debrid_claims
// and fails on a scan of the table.
func sqliteIndexSearches(t *testing.T, db *sql.DB, query string, args []any) []string {
	t.Helper()
	rows, err := db.QueryContext(t.Context(), `EXPLAIN QUERY PLAN `+query, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		switch {
		case strings.HasPrefix(detail, "SCAN debrid_claims"):
			t.Fatalf("plan scans the claims: %q", detail)
		case strings.HasPrefix(detail, "SEARCH debrid_claims"):
			out = append(out, detail)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// postgresIndexSearches returns the index conditions of the plan's reads
// of debrid_claims and fails on a sequential scan of the table.
func postgresIndexSearches(t *testing.T, db *sql.DB, query string, args []any) []string {
	t.Helper()
	var doc string
	if err := db.QueryRowContext(t.Context(), `EXPLAIN (FORMAT JSON) `+query, args...).Scan(&doc); err != nil {
		t.Fatal(err)
	}
	var plans []struct{ Plan map[string]any }
	if err := json.Unmarshal([]byte(doc), &plans); err != nil || len(plans) != 1 {
		t.Fatalf("plan %s: %v", doc, err)
	}
	var out []string
	var walk func(n map[string]any)
	walk = func(n map[string]any) {
		kind, _ := n["Node Type"].(string)
		rel, _ := n["Relation Name"].(string)
		if kind == "Seq Scan" && rel == "debrid_claims" {
			t.Fatalf("plan scans the claims: %s", doc)
		}
		if cond, _ := n["Index Cond"].(string); cond != "" {
			out = append(out, cond)
		}
		children, _ := n["Plans"].([]any)
		for _, c := range children {
			if m, ok := c.(map[string]any); ok {
				walk(m)
			}
		}
	}
	walk(plans[0].Plan)
	return out
}
