package newznab

import (
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
	"github.com/braedonsaunders/ether/internal/vault"
)

const playableNZB = `<nzb><file subject="Movie.2020.1080p.mkv" poster="A"><groups><group>g</group></groups><segments><segment bytes="500" number="1">p1@x</segment><segment bytes="500" number="2">p2@x</segment></segments></file></nzb>`

// fetchStep is one answer seen by a caller: the error class, whether bytes
// came back, the indexer downloads so far, and the database statements the
// call ran on its own context.
type fetchStep struct {
	err     string
	body    bool
	grabs   int64
	queries int64
}

// neverTwiceRun drives one sequence of operations against two indexers that
// serve the same document, sharing one vault and database.
type neverTwiceRun struct {
	t       *testing.T
	db      *sql.DB
	lib     vault.Store
	clients map[string]*Client
	now     time.Time
	grabs   atomic.Int64
	server  *httptest.Server
}

func newNeverTwiceRun(t *testing.T, body, path string) *neverTwiceRun {
	t.Helper()
	run := &neverTwiceRun{t: t, now: time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC), clients: map[string]*Client{}}
	run.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		run.grabs.Add(1)
		fmt.Fprint(w, body)
	}))
	t.Cleanup(run.server.Close)
	if path == "pg" {
		run.db = store.OpenTest(t)
		if store.DialectOf(run.db) != store.Postgres {
			t.Skip("PostgreSQL not configured")
		}
	} else {
		db, err := store.OpenPath(t.Context(), filepath.Join(t.TempDir(), "ether.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		run.db = db
	}
	lib, err := vault.Open(t.Context(), vault.Options{Dir: t.TempDir(), DB: run.db})
	if err != nil {
		t.Fatal(err)
	}
	run.lib = lib
	for _, id := range []string{"idx1", "idx2"} {
		cfg := config.Indexer{ID: id, Name: id, URL: run.server.URL, APIKey: "secret", Enabled: true}
		c := New(cfg, run.db, Options{Vault: lib, Now: func() time.Time { return run.now }})
		t.Cleanup(c.cacheWriter.close)
		run.clients[id] = c
	}
	return run
}

func (run *neverTwiceRun) release(indexer, guid, link string) core.Release {
	return core.Release{ID: releaseID(indexer, guid, ""), IndexerID: indexer, GUID: guid, Name: "Movie.2020.1080p.WEB-DL", Size: 1000,
		NZBURL: run.server.URL + "/nzb?id=" + link}
}

// do runs one operation and returns what a fetch saw (zero for the others).
//
//	play:<idx>:<guid>:<link>  a Play fetch        bg:<idx>:<guid>:<link>  a warm-up fetch
//	evict:<idx>:<guid>        the size cap drops the stored record
//	purge:<idx>:<guid>        the owner removes the stored record
//	later                     six minutes pass
func (run *neverTwiceRun) do(op string) fetchStep {
	t := run.t
	parts := strings.Split(op, ":")
	switch parts[0] {
	case "later":
		run.now = run.now.Add(6 * time.Minute)
		return fetchStep{}
	case "evict", "purge":
		dead := map[string]int{"evict": 2, "purge": 1}[parts[0]]
		key, found, err := run.lib.ByAlias(t.Context(), parts[1], releaseID(parts[1], parts[2], ""))
		if err != nil || !found {
			t.Fatalf("%s: no stored record (%v)", op, err)
		}
		if _, err := run.db.ExecContext(t.Context(), `UPDATE vault_releases SET dead=? WHERE key=?`, dead, key); err != nil {
			t.Fatal(err)
		}
		return fetchStep{}
	}
	c := run.clients[parts[1]]
	ctx := core.WithIndexerPurpose(t.Context(), core.IndexerPurposePlayback)
	if parts[0] == "bg" {
		ctx = core.WithIndexerPurpose(core.WithSpeculativeGrabs(core.WithUnattendedSearch(t.Context())), core.IndexerPurposeWarmup)
	}
	ctx, stats := store.WithQueryStats(ctx)
	b, err := c.FetchNZB(ctx, run.release(parts[1], parts[2], parts[3]))
	waitPayloadWrites(t, c.cacheWriter)
	waitRejectedKeeps(t, c)
	return fetchStep{err: fetchErrName(err), body: len(b) > 0, grabs: run.grabs.Load(), queries: stats.Queries()}
}

type neverTwiceCase struct {
	name     string
	body     string
	ops      []string
	sqlite   []fetchStep // one per op that fetches; Play writes through the queue
	postgres []fetchStep // Play stores synchronously (cross-node grab lock)
}

func runNeverTwice(t *testing.T, cases []neverTwiceCase) {
	for _, path := range []string{"sqlite", "pg"} {
		for _, tc := range cases {
			t.Run(path+"/"+tc.name, func(t *testing.T) {
				run := newNeverTwiceRun(t, tc.body, path)
				var got []fetchStep
				for _, op := range tc.ops {
					if s := run.do(op); s != (fetchStep{}) {
						got = append(got, s)
					}
				}
				want := tc.sqlite
				if path == "pg" {
					want = tc.postgres
				}
				if fmt.Sprint(got) != fmt.Sprint(want) {
					t.Fatalf("steps\n got %v\nwant %v", got, want)
				}
			})
		}
	}
}

// Play's fetch answers, indexer downloads and database statements before the
// never-fetch-twice change (the values are the current code's).
func TestPlayFetchCounts(t *testing.T) {
	ok := func(grabs, queries int64) fetchStep { return fetchStep{"", true, grabs, queries} }
	fail := func(err string, grabs, queries int64) fetchStep { return fetchStep{err, false, grabs, queries} }
	runNeverTwice(t, []neverTwiceCase{
		{"good twice", playableNZB, []string{"play:idx1:g1:a", "play:idx1:g1:a"},
			[]fetchStep{ok(1, 9), ok(1, 2)}, []fetchStep{ok(1, 23), ok(1, 2)}},
		{"good, other guid then other link", playableNZB, []string{"play:idx1:g1:a", "play:idx1:g2:a", "play:idx1:g1:b"},
			[]fetchStep{ok(1, 9), ok(2, 9), ok(2, 2)}, []fetchStep{ok(1, 23), ok(2, 22), ok(2, 2)}},
		{"good on two indexers", playableNZB, []string{"play:idx1:g1:a", "play:idx2:g1:a"},
			[]fetchStep{ok(1, 9), ok(2, 9)}, []fetchStep{ok(1, 23), ok(2, 22)}},
		{"good evicted", playableNZB, []string{"play:idx1:g1:a", "evict:idx1:g1", "play:idx1:g1:a", "bg:idx1:g1:a"},
			[]fetchStep{ok(1, 9), ok(2, 9), ok(2, 3)}, []fetchStep{ok(1, 23), ok(2, 23), ok(2, 3)}},
		{"good evicted, warm-up first", playableNZB, []string{"play:idx1:g1:a", "evict:idx1:g1", "bg:idx1:g1:a", "play:idx1:g1:a"},
			[]fetchStep{ok(1, 9), ok(2, 22), ok(2, 2)}, []fetchStep{ok(1, 23), ok(2, 26), ok(2, 2)}},
		{"good purged", playableNZB, []string{"play:idx1:g1:a", "purge:idx1:g1", "play:idx1:g1:a"},
			[]fetchStep{ok(1, 9), fail("vault: not found", 1, 3)}, []fetchStep{ok(1, 23), fail("vault: not found", 1, 3)}},
		{"sparse", unplayableSparseNZB, []string{"play:idx1:g1:a", "play:idx1:g1:a", "later", "play:idx1:g1:a", "bg:idx1:g1:a", "play:idx2:g1:a"},
			[]fetchStep{ok(1, 9), ok(2, 9), ok(3, 9), ok(4, 15), ok(5, 9)},
			[]fetchStep{ok(1, 15), fail("payload missing", 1, 6), ok(2, 15), fail("payload missing", 2, 6), ok(3, 15)}},
		{"executable", unplayableExecutableNZB, []string{"play:idx1:g1:a", "play:idx1:g1:a", "later", "play:idx1:g1:a", "bg:idx1:g1:a"},
			[]fetchStep{ok(1, 9), ok(2, 9), ok(3, 9), fail("not media", 4, 15)},
			[]fetchStep{fail("not media", 1, 15), fail("not media", 2, 15), fail("not media", 3, 15), fail("not media", 4, 18)}},
	})
}
