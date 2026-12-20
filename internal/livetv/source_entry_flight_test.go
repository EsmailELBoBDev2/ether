package livetv

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/store"
)

// A request and the app-availability check it enqueues can find the same
// sources expired at once. Each expired source is read once between them,
// on every cold run, however the two goroutines interleave.
func TestSourceEntryReadsEachExpiredSourceOnce(t *testing.T) {
	// Real time plus an offset each cold run moves past the cache lifetime.
	var offset atomic.Int64
	s := testService(t, Options{Now: func() time.Time { return time.Now().Add(time.Duration(offset.Load())) }})
	ctx := t.Context()
	var ids []string
	for i := range 4 {
		src, err := s.ImportSource(ctx, Source{ID: fmt.Sprintf("src-%d", i), Name: fmt.Sprintf("IPTV %d", i), Playlist: m3uFixture(fmt.Sprintf("c%d=C%d", i, i))})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, src.ID)
	}
	for run := range 20 {
		offset.Add(int64(authCacheTTL + time.Second))
		requestCtx, request := store.WithQueryStats(ctx)
		checkCtx, check := store.WithQueryStats(context.WithoutCancel(ctx))
		start := make(chan struct{})
		var wg sync.WaitGroup
		for _, read := range []context.Context{requestCtx, checkCtx} {
			wg.Go(func() {
				<-start
				for _, id := range ids {
					if _, err := s.sourceEntry(read, id); err != nil {
						t.Error(err)
					}
				}
			})
		}
		close(start)
		wg.Wait()
		if got := request.Queries() + check.Queries(); got != int64(len(ids)) {
			t.Fatalf("cold run %d read %d source rows for %d sources (request %d, check %d)", run, got, len(ids), request.Queries(), check.Queries())
		}
		t.Logf("cold run %d: request read %d, check read %d", run, request.Queries(), check.Queries())
	}
}

// A reader that joined a load which then failed makes its own attempt; one
// that joined a load which succeeded reads nothing itself.
func TestSourceEntryJoinerOfFailedLoadReadsItself(t *testing.T) {
	s := testService(t, Options{})
	ctx := t.Context()
	if _, err := s.ImportSource(ctx, Source{ID: "src", Name: "IPTV", Playlist: m3uFixture("a=A")}); err != nil {
		t.Fatal(err)
	}
	for _, failed := range []bool{true, false} {
		c := &s.authCache
		c.mu.Lock()
		delete(c.m, "src")
		load := &sourceLoad{gen: c.gen, done: make(chan struct{}), entry: authEntry{name: "from the leader"}}
		if failed {
			load.err = context.Canceled
		}
		if c.loading == nil {
			c.loading = map[string]*sourceLoad{}
		}
		c.loading["src"] = load
		c.mu.Unlock()

		joinCtx, joiner := store.WithQueryStats(ctx)
		got := make(chan authEntry, 1)
		go func() {
			e, err := s.sourceEntry(joinCtx, "src")
			if err != nil {
				t.Error(err)
			}
			got <- e
		}()
		// The joiner waits on the load; nothing it does depends on how long.
		close(load.done)
		e := <-got
		c.mu.Lock()
		delete(c.loading, "src")
		c.mu.Unlock()
		if failed && (joiner.Queries() != 1 || e.name == "from the leader") {
			t.Fatalf("after a failed load the joiner read %d rows and got %q", joiner.Queries(), e.name)
		}
		if !failed && (joiner.Queries() != 0 || e.name != "from the leader") {
			t.Fatalf("after a shared load the joiner read %d rows and got %q", joiner.Queries(), e.name)
		}
	}
}
