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
//	drop:<idx>:<guid>         the rejected cap drops the kept document
//	later                     six minutes pass
func (run *neverTwiceRun) do(op string) fetchStep {
	t := run.t
	parts := strings.Split(op, ":")
	switch parts[0] {
	case "later":
		run.now = run.now.Add(6 * time.Minute)
		return fetchStep{}
	case "drop":
		_, found, err := run.lib.(vault.OutcomeReader).OutcomeByAlias(t.Context(), parts[1], releaseID(parts[1], parts[2], ""))
		if err != nil || !found {
			t.Fatalf("%s: no rejected record (%v)", op, err)
		}
		if _, err := run.db.ExecContext(t.Context(), `UPDATE vault_releases SET dead=4 WHERE dead=3`); err != nil {
			t.Fatal(err)
		}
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

// Play's fetch answers, indexer downloads and database statements. A release
// the vault knows is answered from what it knows: a rejected one gives the
// answer its download gave without downloading it again, a removed one stays
// refused, and an evicted good one is downloaded again for Play only. Rows
// whose answers differ from the code before this change say so; every
// other value only lost statements.
func TestPlayFetchCounts(t *testing.T) {
	ok := func(grabs, queries int64) fetchStep { return fetchStep{"", true, grabs, queries} }
	fail := func(err string, grabs, queries int64) fetchStep { return fetchStep{err, false, grabs, queries} }
	runNeverTwice(t, []neverTwiceCase{
		{"good twice", playableNZB, []string{"play:idx1:g1:a", "play:idx1:g1:a"},
			[]fetchStep{ok(1, 8), ok(1, 2)}, []fetchStep{ok(1, 21), ok(1, 2)}},
		// Changed: the same link under another GUID is the same release
		// (before: sqlite ok(1, 9), ok(2, 9), ok(2, 2); pg ok(1, 23), ok(2, 22), ok(2, 2)).
		{"good, other guid then other link", playableNZB, []string{"play:idx1:g1:a", "play:idx1:g2:a", "play:idx1:g1:b"},
			[]fetchStep{ok(1, 8), ok(1, 2), ok(1, 2)}, []fetchStep{ok(1, 21), ok(1, 2), ok(1, 2)}},
		{"good on two indexers", playableNZB, []string{"play:idx1:g1:a", "play:idx2:g1:a"},
			[]fetchStep{ok(1, 8), ok(2, 8)}, []fetchStep{ok(1, 21), ok(2, 20)}},
		{"good evicted", playableNZB, []string{"play:idx1:g1:a", "evict:idx1:g1", "play:idx1:g1:a", "bg:idx1:g1:a"},
			[]fetchStep{ok(1, 8), ok(2, 8), ok(2, 3)}, []fetchStep{ok(1, 21), ok(2, 21), ok(2, 3)}},
		// Changed: a warm-up does not download an evicted release again; Play
		// does (before: sqlite ok(1, 9), ok(2, 22), ok(2, 2); pg ok(1, 23), ok(2, 26), ok(2, 2)).
		{"good evicted, warm-up first", playableNZB, []string{"play:idx1:g1:a", "evict:idx1:g1", "bg:idx1:g1:a", "play:idx1:g1:a"},
			[]fetchStep{ok(1, 8), fail("play only", 1, 1), ok(2, 8)}, []fetchStep{ok(1, 21), fail("play only", 1, 1), ok(2, 21)}},
		{"good purged", playableNZB, []string{"play:idx1:g1:a", "purge:idx1:g1", "play:idx1:g1:a"},
			[]fetchStep{ok(1, 8), fail("vault: not found", 1, 1)}, []fetchStep{ok(1, 21), fail("vault: not found", 1, 1)}},
		// Changed: one download, then the kept document (before: sqlite one
		// download per fetch, ok(1..5); pg every other Play "payload missing").
		{"sparse", unplayableSparseNZB, []string{"play:idx1:g1:a", "play:idx1:g1:a", "later", "play:idx1:g1:a", "bg:idx1:g1:a", "play:idx2:g1:a"},
			[]fetchStep{ok(1, 8), ok(1, 2), ok(1, 1), ok(1, 1), ok(2, 8)},
			[]fetchStep{ok(1, 13), ok(1, 2), ok(1, 1), ok(1, 1), ok(2, 13)}},
		// Changed: one download, then the same refusal (before: sqlite
		// handed the next Plays the bytes and downloaded each time, ok(1..3)
		// then not media at 4; pg refused but downloaded each time).
		{"executable", unplayableExecutableNZB, []string{"play:idx1:g1:a", "play:idx1:g1:a", "later", "play:idx1:g1:a", "bg:idx1:g1:a"},
			[]fetchStep{ok(1, 8), fail("not media", 1, 1), fail("not media", 1, 0), fail("not media", 1, 0)},
			[]fetchStep{fail("not media", 1, 13), fail("not media", 1, 1), fail("not media", 1, 0), fail("not media", 1, 0)}},
		// The one intended change of answer: today the queued path hands a
		// Play the bytes of an NZB already refused as executable (before:
		// sqlite ok(1, 9), ok(2, 9)); now it gets the same refusal as
		// everywhere else.
		{"executable, Play again on the queued path", unplayableExecutableNZB, []string{"play:idx1:g1:a", "play:idx1:g1:a"},
			[]fetchStep{ok(1, 8), fail("not media", 1, 1)},
			[]fetchStep{fail("not media", 1, 13), fail("not media", 1, 1)}},
		// New: the rejected cap dropped the kept document; never downloaded again.
		{"sparse, kept document dropped", unplayableSparseNZB, []string{"play:idx1:g1:a", "drop:idx1:g1", "play:idx1:g1:a", "bg:idx1:g1:a"},
			[]fetchStep{ok(1, 8), fail("payload missing", 1, 1), fail("payload missing", 1, 0)},
			[]fetchStep{ok(1, 13), fail("payload missing", 1, 1), fail("payload missing", 1, 0)}},
		{"executable, kept document dropped", unplayableExecutableNZB, []string{"play:idx1:g1:a", "drop:idx1:g1", "play:idx1:g1:a", "bg:idx1:g1:a"},
			[]fetchStep{ok(1, 8), fail("not media", 1, 1), fail("not media", 1, 0)},
			[]fetchStep{fail("not media", 1, 13), fail("not media", 1, 1), fail("not media", 1, 0)}},
	})
}

// The rejected answers kept in memory never pass their bound; the oldest go.
func TestKnownRejectedAnswersAreBounded(t *testing.T) {
	var k knownRejected
	alias := func(i int) []vault.Alias { return []vault.Alias{{Indexer: "idx1", ID: fmt.Sprint(i)}} }
	for i := range knownRejectedLimit + 10 {
		k.remember(alias(i), vault.Known{Key: vault.Key(fmt.Sprint(i)), State: vault.OutcomeRejected})
		if n := k.cache.Len(); n > knownRejectedLimit {
			t.Fatalf("after %d answers the cache holds %d, bound %d", i+1, n, knownRejectedLimit)
		}
	}
	if n := k.cache.Len(); n != knownRejectedLimit {
		t.Fatalf("cache holds %d, want exactly the bound %d", n, knownRejectedLimit)
	}
	if _, ok := k.get(alias(9)); ok {
		t.Fatal("an answer past the bound was kept")
	}
	if got, ok := k.get(alias(knownRejectedLimit + 9)); !ok || got.Key != vault.Key(fmt.Sprint(knownRejectedLimit+9)) {
		t.Fatalf("newest answer = %+v, %v", got, ok)
	}
}

// A release downloaded again because the size cap evicted it is marked in
// the download record; a warm-up refused for it leaves no row.
func TestFetchRecordMarksDownloadsAfterEviction(t *testing.T) {
	run := newNeverTwiceRun(t, playableNZB, "sqlite")
	for _, op := range []string{"play:idx1:g1:a", "evict:idx1:g1", "later", "bg:idx1:g1:a", "play:idx1:g1:a"} {
		run.do(op)
	}
	rows := fetchRows(t, run.clients["idx1"])
	if len(rows) != 2 || !rows[0].AfterEviction || rows[1].AfterEviction {
		t.Fatalf("rows = %+v, want two, the newest marked after eviction", rows)
	}
}

// Two nodes on one database: a release one node downloaded is never
// downloaded again by the other, whether the vault directory is shared or
// not, and two Plays at once download it exactly once.
func TestPlayFetchCountsAcrossNodes(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		shared     bool
		second     fetchStep // node b's answer after node a's download
	}{
		{"good, shared", playableNZB, true, fetchStep{"", true, 1, 0}},
		{"good, separate", playableNZB, false, fetchStep{"payload missing", false, 1, 0}},
		{"sparse, shared", unplayableSparseNZB, true, fetchStep{"", true, 1, 0}},
		{"sparse, separate", unplayableSparseNZB, false, fetchStep{"payload missing", false, 1, 0}},
		{"executable, shared", unplayableExecutableNZB, true, fetchStep{"not media", false, 1, 0}},
		{"executable, separate", unplayableExecutableNZB, false, fetchStep{"not media", false, 1, 0}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var grabs atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				grabs.Add(1)
				fmt.Fprint(w, tc.body)
			}))
			t.Cleanup(server.Close)
			db := store.OpenTest(t)
			if store.DialectOf(db) != store.Postgres {
				t.Skip("PostgreSQL not configured")
			}
			dirA := t.TempDir()
			dirB := dirA
			if !tc.shared {
				dirB = t.TempDir()
			}
			node := func(id, dir string) *Client {
				lib, err := vault.Open(t.Context(), vault.Options{Dir: dir, DB: db, NodeID: id, Shared: tc.shared})
				if err != nil {
					t.Fatal(err)
				}
				c := New(config.Indexer{ID: "idx1", Name: "idx1", URL: server.URL, APIKey: "secret", Enabled: true}, db, Options{Vault: lib})
				t.Cleanup(c.cacheWriter.close)
				return c
			}
			a, b := node("a", dirA), node("b", dirB)
			r := core.Release{ID: releaseID("idx1", "g1", ""), IndexerID: "idx1", GUID: "g1", Name: "Movie.2020.1080p.WEB-DL", Size: 1000, NZBURL: server.URL + "/nzb?id=1"}
			play := func(c *Client) fetchStep {
				body, err := c.FetchNZB(core.WithIndexerPurpose(t.Context(), core.IndexerPurposePlayback), r)
				waitPayloadWrites(t, c.cacheWriter)
				waitRejectedKeeps(t, c)
				return fetchStep{err: fetchErrName(err), body: len(body) > 0, grabs: grabs.Load()}
			}
			if got := play(a); got.grabs != 1 {
				t.Fatalf("node a: %+v, want one download", got)
			}
			if got := play(b); got != tc.second {
				t.Fatalf("node b: %+v, want %+v", got, tc.second)
			}
			if got := play(a); got.grabs != 1 {
				t.Fatalf("node a again: %+v, want no new download", got)
			}
		})
	}
	t.Run("good, two Plays at once", func(t *testing.T) {
		var grabs atomic.Int64
		release := make(chan struct{})
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			grabs.Add(1)
			<-release
			fmt.Fprint(w, playableNZB)
		}))
		t.Cleanup(server.Close)
		db := store.OpenTest(t)
		if store.DialectOf(db) != store.Postgres {
			t.Skip("PostgreSQL not configured")
		}
		dir := t.TempDir()
		var clients []*Client
		for _, id := range []string{"a", "b"} {
			lib, err := vault.Open(t.Context(), vault.Options{Dir: dir, DB: db, NodeID: id, Shared: true})
			if err != nil {
				t.Fatal(err)
			}
			c := New(config.Indexer{ID: "idx1", Name: "idx1", URL: server.URL, APIKey: "secret", Enabled: true}, db, Options{Vault: lib})
			t.Cleanup(c.cacheWriter.close)
			clients = append(clients, c)
		}
		r := core.Release{ID: releaseID("idx1", "g1", ""), IndexerID: "idx1", GUID: "g1", Name: "Movie.2020.1080p.WEB-DL", Size: 1000, NZBURL: server.URL + "/nzb?id=1"}
		errs := make(chan error, 2)
		for _, c := range clients {
			go func() {
				body, err := c.FetchNZB(core.WithIndexerPurpose(t.Context(), core.IndexerPurposePlayback), r)
				if err == nil && len(body) == 0 {
					err = fmt.Errorf("no bytes")
				}
				errs <- err
			}()
		}
		deadline := time.Now().Add(5 * time.Second)
		for grabs.Load() == 0 && time.Now().Before(deadline) {
			time.Sleep(5 * time.Millisecond)
		}
		time.Sleep(200 * time.Millisecond) // the other node is waiting on the grab lock
		close(release)
		for range clients {
			if err := <-errs; err != nil {
				t.Fatal(err)
			}
		}
		if n := grabs.Load(); n != 1 {
			t.Fatalf("two nodes downloaded %d times, want exactly once", n)
		}
	})
}

// A Play arriving while a warm-up is refused for an evicted release replaces
// that fetch (nothing was sent) and downloads the release.
func TestPlayJoiningARefusedWarmUpDownloadsTheEvictedRelease(t *testing.T) {
	run := newNeverTwiceRun(t, playableNZB, "sqlite")
	run.do("play:idx1:g1:a")
	run.do("evict:idx1:g1")
	c := run.clients["idx1"]
	r := run.release("idx1", "g1", "a")
	f := &nzbFlight{key: nzbFlightKey(r), done: make(chan struct{}), background: true, err: ErrEvictedForPlay, waiters: 1, readers: 1, cancel: func() {}}
	close(f.done)
	c.nzbFlightMu.Lock()
	c.nzbFlights[f.key] = f
	c.nzbFlightMu.Unlock()
	body, err := c.FetchNZB(core.WithIndexerPurpose(t.Context(), core.IndexerPurposePlayback), r)
	if err != nil || len(body) == 0 || run.grabs.Load() != 2 {
		t.Fatalf("Play after a refused warm-up: %v, %d bytes, %d downloads", err, len(body), run.grabs.Load())
	}
}
