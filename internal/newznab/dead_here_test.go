package newznab

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
	"github.com/braedonsaunders/ether/internal/vault"
)

// The owner's check of an indexer release Play refuses (its stored copy was
// proved dead on the current providers) finds that stored record without a
// download, through any identity the release has; every other release is
// left to the ordinary check. Once a check finds the copy whole, Play serves
// it again, still without a download.
func TestDeadHereKeyNamesTheStoredRecord(t *testing.T) {
	for _, path := range []string{"sqlite", "pg"} {
		for _, tc := range []struct {
			name, dead string
			pack       bool
			found      bool
		}{
			{"proved dead here", "S1", false, true},
			{"proved dead here, asked for an episode of the pack", "S1", true, true},
			{"seen dead mid-play here", "p.S1", false, false},
			{"proved dead on other providers", "S0", false, false},
			{"healthy", "", false, false},
		} {
			t.Run(path+"/"+tc.name, func(t *testing.T) {
				run := newNeverTwiceRun(t, playableNZB, path)
				run.do("play:idx1:g1:l1")
				stored, _, err := run.lib.ByAlias(t.Context(), "idx1", releaseID("idx1", "g1", ""))
				if err != nil || stored == "" {
					t.Fatalf("not stored: %v", err)
				}
				if tc.dead != "" {
					run.do("dead:" + tc.dead + ":idx1:g1")
				}
				rel := run.release("idx1", "g1", "l1")
				if tc.pack {
					rel.Target = &core.ReleaseTarget{PackID: rel.ID}
					rel.ID += "-e2"
				}
				m := &Manager{clients: []*Client{run.clients["idx1"], run.clients["idx2"]}}
				grabs := run.grabs.Load()
				k, err := m.DeadHereKey(t.Context(), rel)
				if err != nil {
					t.Fatal(err)
				}
				if want := map[bool]vault.Key{true: stored, false: ""}[tc.found]; k != want {
					t.Fatalf("key %q, want %q", k, want)
				}
				if run.grabs.Load() != grabs {
					t.Fatal("the lookup downloaded")
				}
				if !tc.found {
					return
				}
				if _, err := run.clients["idx1"].FetchNZB(t.Context(), rel); !errors.Is(err, core.ErrReleaseRejected) {
					t.Fatalf("Play before the check: %v, want refused", err)
				}
				if err := vault.MarkChecked(t.Context(), run.lib, k, vault.HealthOK, "S1"); err != nil {
					t.Fatal(err)
				}
				if body, err := run.clients["idx1"].FetchNZB(t.Context(), rel); err != nil || len(body) == 0 {
					t.Fatalf("Play after a healthy check: %v", err)
				}
				if run.grabs.Load() != grabs {
					t.Fatal("Play downloaded again")
				}
				if k, err := m.DeadHereKey(t.Context(), rel); err != nil || k != "" {
					t.Fatalf("after a healthy check: %q %v", k, err)
				}
			})
		}
	}
}

// A release exactly as an indexer search returns it (no protocol set: the
// zero value is Usenet) passes the indexer-release gate, and once its stored
// copy is proved dead here the lookup names that copy.
func TestDeadHereKeyFindsASearchResult(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("t") != "" {
			fmt.Fprintf(w, `<rss version="2.0"><channel><item><title>Movie.2020.1080p.WEB-DL</title><guid>g1</guid>`+
				`<enclosure url="%s/nzb?id=1" length="1000" type="application/x-nzb"/></item></channel></rss>`, srv.URL)
			return
		}
		fmt.Fprint(w, playableNZB)
	}))
	defer srv.Close()
	db := store.OpenTest(t)
	lib, err := vault.Open(t.Context(), vault.Options{Dir: t.TempDir(), DB: db})
	if err != nil {
		t.Fatal(err)
	}
	lib.(vault.HealthScope).SetProviderScope("S1")
	m := NewManager(db, []config.Indexer{testConfig(srv.URL)}, Options{Vault: lib})
	defer m.Close()
	results, err := m.Search(t.Context(), core.SearchRequest{Title: "Movie", Year: 2020})
	if err != nil || len(results) != 1 {
		t.Fatalf("search: %d results (%v)", len(results), err)
	}
	rel := results[0]
	if rel.Protocol != core.ProtocolUsenet || !IndexerUsenetRelease(rel) {
		t.Fatalf("a search result fails the indexer-release gate: protocol %q", rel.Protocol)
	}
	if _, err := m.FetchNZB(t.Context(), rel); err != nil {
		t.Fatal(err)
	}
	k, found, err := lib.ByAlias(t.Context(), rel.IndexerID, rel.ID)
	for deadline := time.Now().Add(10 * time.Second); !found && err == nil && time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		k, found, err = lib.ByAlias(t.Context(), rel.IndexerID, rel.ID)
	}
	if err != nil || !found {
		t.Fatalf("not stored: %v", err)
	}
	if _, err := db.ExecContext(t.Context(), `UPDATE vault_releases SET health=?,outcome_scope='S1' WHERE key=?`, vault.HealthDead, k); err != nil {
		t.Fatal(err)
	}
	if got, err := m.DeadHereKey(t.Context(), rel); err != nil || got != k {
		t.Fatalf("lookup of the search result: %q (%v), want %q", got, err, k)
	}
}
