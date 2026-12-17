package newznab

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
	"github.com/braedonsaunders/ether/internal/vault"
)

// gatedVault holds every put that keeps a rejected record until released.
type gatedVault struct {
	vault.Store
	gate chan struct{}
}

func (g gatedVault) Put(ctx context.Context, req vault.PutRequest) (vault.Key, error) {
	if req.KeepRejected {
		<-g.gate
	}
	return g.Store.Put(ctx, req)
}

// Keeping an unplayable NZB never sits on the caller's path: with the vault
// writer held, the fetch answers at once, and the record is kept afterwards.
func TestUnplayableNZBRetentionNeverDelaysTheFetch(t *testing.T) {
	for _, body := range []struct{ xml, reason string }{
		{unplayableSparseNZB, vault.RejectSparse},
		{unplayableExecutableNZB, vault.RejectExecutable},
	} {
		for _, path := range []string{"direct", "sync", "queued", "postgres"} {
			t.Run(body.reason+" "+path, func(t *testing.T) {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, body.xml) }))
				t.Cleanup(server.Close)
				ctx := t.Context()
				vaultDB := store.OpenTest(t)
				if path == "postgres" && store.DialectOf(vaultDB) != store.Postgres {
					t.Skip("PostgreSQL not configured")
				}
				lib, err := vault.Open(ctx, vault.Options{Dir: t.TempDir(), DB: vaultDB})
				if err != nil {
					t.Fatal(err)
				}
				gate := make(chan struct{})
				released := false
				release := func() {
					if !released {
						released = true
						close(gate)
					}
				}
				t.Cleanup(release)
				opts := Options{Vault: gatedVault{Store: lib, gate: gate}}
				var c *Client
				switch path {
				case "direct":
					c = New(testConfig(server.URL), nil, opts)
				case "postgres":
					c = New(testConfig(server.URL), vaultDB, opts)
					ctx = core.WithIndexerPurpose(ctx, core.IndexerPurposePlayback)
				default:
					db, err := store.OpenPath(ctx, filepath.Join(t.TempDir(), "ether.db"))
					if err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() { db.Close() })
					c = New(testConfig(server.URL), db, opts)
					if path == "queued" {
						ctx = core.WithIndexerPurpose(ctx, core.IndexerPurposePlayback)
					}
				}
				if c.cacheWriter != nil {
					t.Cleanup(c.cacheWriter.close)
				}
				done := make(chan error, 1)
				go func() {
					_, err := c.FetchNZB(ctx, core.Release{ID: "r1", GUID: "g1", Name: "Movie.2020.1080p", NZBURL: server.URL + "/nzb?id=g1"})
					done <- err
				}()
				select {
				case <-done:
				case <-time.After(3 * time.Second):
					release()
					t.Fatal("the fetch waited for the vault to keep the rejected document")
				}
				release()
				deadline := time.Now().Add(10 * time.Second)
				for {
					o, found, err := lib.(vault.OutcomeReader).OutcomeByAlias(ctx, "idx1", "r1")
					if err != nil {
						t.Fatal(err)
					}
					if found {
						if o.State != vault.OutcomeRejected || o.Reason != body.reason {
							t.Fatalf("outcome %+v", o)
						}
						return
					}
					if time.Now().After(deadline) {
						t.Fatal("the rejected document was never kept")
					}
					time.Sleep(10 * time.Millisecond)
				}
			})
		}
	}
}

// The background keep is not the caller's work: none of its statements are
// counted on the fetch's context.
func TestUnplayableNZBRetentionIsNotCountedOnTheFetch(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, unplayableSparseNZB) }))
	t.Cleanup(server.Close)
	db := store.OpenTest(t)
	lib, err := vault.Open(t.Context(), vault.Options{Dir: t.TempDir(), DB: db})
	if err != nil {
		t.Fatal(err)
	}
	gate := make(chan struct{})
	c := New(testConfig(server.URL), db, Options{Vault: gatedVault{Store: lib, gate: gate}})
	t.Cleanup(c.cacheWriter.close)
	ctx, stats := store.WithQueryStats(t.Context())
	if _, err := c.FetchNZB(ctx, core.Release{ID: "r1", GUID: "g1", Name: "Movie.2020.1080p", NZBURL: server.URL + "/nzb?id=g1"}); err != nil {
		t.Fatal(err)
	}
	before := stats.Queries()
	close(gate)
	waitRejectedKeeps(t, c)
	if _, found, err := lib.(vault.OutcomeReader).OutcomeByAlias(t.Context(), "idx1", "r1"); err != nil || !found {
		t.Fatalf("not kept: %v", err)
	}
	if after := stats.Queries(); after != before {
		t.Fatalf("the fetch's statements grew from %d to %d after it returned", before, after)
	}
}
