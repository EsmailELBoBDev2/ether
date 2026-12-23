package newznab

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

// A viewer gets the indexer's answer while other work holds the indexer's
// accounting row. The charge and the count follow once the row is free.
func TestPlayDoesNotWaitForAccountingAfterTheAnswer(t *testing.T) {
	db := store.OpenTest(t)
	if store.DialectOf(db) != store.Postgres {
		t.Skip("SQLite has its own test")
	}
	var other *sql.Tx
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var err error
		if other, err = db.BeginTx(context.Background(), nil); err == nil {
			_, err = other.Exec(`UPDATE newznab_budget SET day=day WHERE indexer_id=?`, "idx1")
		}
		if err != nil {
			t.Error(err)
		}
		fmt.Fprint(w, playableNZB)
	}))
	defer srv.Close()
	cfg := testConfig(srv.URL)
	cfg.ID = "idx1"
	c := New(cfg, db, Options{Vault: &testVault{}, HTTPClient: srv.Client()})
	ctx := core.WithIndexerPurpose(t.Context(), core.IndexerPurposePlayback)
	body, err := c.FetchNZB(ctx, core.Release{ID: "r1", GUID: "g1", IndexerID: "idx1", Name: "Movie.2020.1080p.WEB-DL", NZBURL: srv.URL + "/nzb?id=g1"})
	if err != nil || len(body) == 0 {
		t.Fatalf("answer = %d bytes, %v", len(body), err)
	}
	if err := other.Rollback(); err != nil {
		t.Fatal(err)
	}
	c.closeUsage(t.Context()) // ends once the queued accounting is written
	var charged, leases, counted int
	if err := db.QueryRowContext(t.Context(), `SELECT (SELECT SUM(grabs) FROM newznab_budget WHERE indexer_id='idx1'),
		(SELECT COUNT(*) FROM newznab_budget_leases)`).Scan(&charged, &leases); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(t.Context(), `SELECT COALESCE(SUM(count),0) FROM newznab_request_usage WHERE indexer_id='idx1'`).Scan(&counted); err != nil {
		t.Fatal(err)
	}
	if charged != 1 || leases != 0 || counted != 1 {
		t.Fatalf("charged %d, open reservations %d, counted %d; want 1, 0, 1", charged, leases, counted)
	}
}
