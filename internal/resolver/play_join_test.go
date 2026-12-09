package resolver

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

// joinPlayCtx is a viewer's Play search with nothing remembered about the
// title, as Resolve marks it (joinRunningSearchKey).
func joinPlayCtx(ctx context.Context) context.Context {
	ctx = core.WithIndexerPurpose(ctx, core.IndexerPurposePlayback)
	return context.WithValue(ctx, joinRunningSearchKey{}, true)
}

// No cache entry is not a remembered miss; an unavailable verdict or a
// cached empty answer is.
func TestSearchRefreshTellsNoEntryFromRememberedMiss(t *testing.T) {
	s := New(&fakeIndexer{}, nil, nil, testCfg(), Options{})
	defer s.Close()
	ctx := t.Context()
	title := matrixTitle()
	req := searchRequestFor(title)
	if refresh, noEntry := s.searchRefresh(ctx, title, req); !refresh || !noEntry {
		t.Fatalf("no entry: refresh %v, noEntry %v", refresh, noEntry)
	}
	s.storeSearchCache(req, nil)
	if refresh, noEntry := s.searchRefresh(ctx, title, req); !refresh || noEntry {
		t.Fatalf("cached empty answer: refresh %v, noEntry %v", refresh, noEntry)
	}
	s.storeSearchCache(req, variantReleases())
	if refresh, noEntry := s.searchRefresh(ctx, title, req); refresh || noEntry {
		t.Fatalf("cached releases: refresh %v, noEntry %v", refresh, noEntry)
	}
	other := &core.Title{Key: core.MovieKey(604), Type: core.TypeMovie, IDs: core.IDs{TMDB: 604}, Title: "Other", Year: 2003}
	s.setAvailability(ctx, int64(other.Key), false, time.Hour)
	if refresh, noEntry := s.searchRefresh(ctx, other, searchRequestFor(other)); !refresh || noEntry {
		t.Fatalf("unavailable verdict: refresh %v, noEntry %v", refresh, noEntry)
	}
}

// A detail page's fresh search is running when Play is pressed with
// nothing remembered: Play waits on it and takes its whole answer, so the
// indexer sees one request.
func TestPlayJoinsRunningDetailSearch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		idx := &refillIndexer{started: make(chan refillSearch, 4), release: make(chan struct{}), results: variantReleases()}
		s := New(idx, nil, nil, testCfg(), Options{})
		defer s.Close()
		title := matrixTitle()
		done := s.RefillSearchCache(title)
		if call := <-idx.started; !call.req.Fresh {
			t.Fatal("detail search did not search fresh")
		}
		got := make(chan []core.Release, 1)
		go func() {
			results, _, err := s.searchCached(joinPlayCtx(t.Context()), searchRequestFor(title), true)
			if err != nil {
				t.Errorf("play search: %v", err)
			}
			got <- results
		}()
		synctest.Wait()
		if n := idx.searches.Load(); n != 1 {
			t.Fatalf("Play started a parallel search: %d searches", n)
		}
		close(idx.release)
		<-done
		if results := <-got; len(results) != len(variantReleases()) {
			t.Fatalf("Play got %d releases, want the detail search's %d", len(results), len(variantReleases()))
		}
		if n := idx.searches.Load(); n != 1 {
			t.Fatalf("indexer searched %d times, want 1", n)
		}
	})
}

// A remembered miss keeps Play's own fresh search, and so does a joined
// search that ends empty: neither proves the title absent to Play.
func TestPlayRememberedMissSearchesFresh(t *testing.T) {
	for _, tc := range []struct {
		name    string
		join    bool
		results []core.Release
	}{
		{name: "remembered miss", results: variantReleases()},
		{name: "joined search found nothing", join: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				idx := &refillIndexer{started: make(chan refillSearch, 4), release: make(chan struct{}), results: tc.results}
				s := New(idx, nil, nil, testCfg(), Options{})
				defer s.Close()
				title := matrixTitle()
				done := s.RefillSearchCache(title)
				<-idx.started
				ctx := core.WithIndexerPurpose(t.Context(), core.IndexerPurposePlayback)
				if tc.join {
					ctx = joinPlayCtx(t.Context())
				}
				got := make(chan bool, 1)
				go func() {
					_, cached, err := s.searchCached(ctx, searchRequestFor(title), true)
					got <- err == nil && !cached
				}()
				synctest.Wait()
				if want := int32(2); !tc.join && idx.searches.Load() != want {
					t.Fatalf("remembered miss did not search fresh: %d searches", idx.searches.Load())
				}
				close(idx.release)
				<-done
				if !<-got {
					t.Fatal("Play search failed")
				}
				calls := []refillSearch{}
				for len(idx.started) > 0 {
					calls = append(calls, <-idx.started)
				}
				if n := idx.searches.Load(); n != 2 || !slices.ContainsFunc(calls, func(c refillSearch) bool { return c.req.Fresh }) {
					t.Fatalf("Play did not search fresh itself: %d searches", n)
				}
			})
		})
	}
}

// Many Plays joining one running detail search, while it streams and
// finishes, stay race-free.
func TestPlayJoinsRunningDetailSearchConcurrently(t *testing.T) {
	idx := &refillIndexer{started: make(chan refillSearch, 64), release: make(chan struct{}), results: variantReleases()}
	s := New(idx, nil, nil, testCfg(), Options{})
	defer s.Close()
	title := matrixTitle()
	done := s.RefillSearchCache(title)
	<-idx.started
	var wg sync.WaitGroup
	var answered atomic.Int32
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(joinPlayCtx(t.Context()), 10*time.Second)
			defer cancel()
			if results, _, err := s.searchCached(ctx, searchRequestFor(title), true); err == nil && len(results) > 0 {
				answered.Add(1)
			}
		}()
	}
	time.Sleep(50 * time.Millisecond)
	close(idx.release)
	<-done
	wg.Wait()
	if answered.Load() != 8 {
		t.Fatalf("%d of 8 Plays got releases", answered.Load())
	}
}
