package newznab

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

func detailCtx(ctx context.Context) context.Context {
	return core.WithIndexerPurpose(ctx, core.IndexerPurposeDetail)
}

func playCtx(ctx context.Context) (context.Context, *core.IndexerJoins) {
	return core.WithIndexerJoins(core.WithIndexerPurpose(ctx, core.IndexerPurposePlayback))
}

// Play follows a background request for the same query once the indexer
// admitted it, and sends nothing itself. Before admission, and when the
// followed request fails or misses part of its answer, Play sends its own.
func TestPlayFollowsAdmittedBackgroundQuery(t *testing.T) {
	for _, tc := range []struct {
		name       string
		follow     bool // followAdmitted set on the flights
		admit      bool
		err        error
		incomplete bool
		wantOwn    bool
	}{
		{name: "admitted", follow: true, admit: true},
		{name: "not admitted", follow: true, wantOwn: true},
		{name: "failed", follow: true, admit: true, err: errors.New("indexer error"), wantOwn: true},
		{name: "cancelled", follow: true, admit: true, err: context.Canceled, wantOwn: true},
		{name: "incomplete", follow: true, admit: true, incomplete: true, wantOwn: true},
		{name: "title flights", admit: true, wantOwn: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				g := searchFlights{followAdmitted: tc.follow}
				started, release := make(chan struct{}), make(chan struct{})
				bgDone := make(chan struct{})
				go func() {
					defer close(bgDone)
					_, _ = g.run(detailCtx(t.Context()), "k", nil, func(ctx context.Context) ([]core.Release, error) {
						if tc.admit {
							noteSearchAdmitted(ctx)
						}
						close(started)
						<-release
						if tc.incomplete {
							core.NoteSearchIncomplete(ctx)
						}
						return []core.Release{{ID: "background"}}, tc.err
					})
				}()
				<-started
				ctx, joins := playCtx(t.Context())
				ctx, coverage := core.WithSearchCoverage(ctx)
				var own atomic.Int32
				var arrived []core.Release
				got := make(chan []core.Release, 1)
				go func() {
					out, err := g.run(ctx, "k", func(rs []core.Release) { arrived = append(arrived, rs...) }, func(context.Context) ([]core.Release, error) {
						own.Add(1)
						return []core.Release{{ID: "own"}}, nil
					})
					if err != nil {
						t.Errorf("play search: %v", err)
					}
					got <- out
				}()
				synctest.Wait()
				if !tc.wantOwn && own.Load() != 0 {
					t.Fatal("Play sent its own request alongside an admitted background one")
				}
				close(release)
				<-bgDone
				out := <-got
				want := "background"
				if tc.wantOwn {
					want = "own"
				}
				if len(out) != 1 || out[0].ID != want {
					t.Fatalf("Play got %v, want %s", out, want)
				}
				wantRequests, wantJoins := int32(0), int64(1)
				if tc.wantOwn {
					wantRequests, wantJoins = 1, 0
				}
				if own.Load() != wantRequests || joins.Count() != wantJoins {
					t.Fatalf("Play sent %d requests and joined %d, want %d and %d", own.Load(), joins.Count(), wantRequests, wantJoins)
				}
				if coverage.Incomplete() {
					t.Fatal("Play's search was marked incomplete")
				}
				if !tc.wantOwn && (len(arrived) != 1 || arrived[0].ID != "background") {
					t.Fatalf("arrivals = %v", arrived)
				}
			})
		})
	}
}

// Background work still follows a running Play request.
func TestBackgroundStillFollowsPlayQuery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := searchFlights{followAdmitted: true}
		started, release := make(chan struct{}), make(chan struct{})
		playDone := make(chan struct{})
		pctx, _ := playCtx(t.Context())
		go func() {
			defer close(playDone)
			_, _ = g.run(pctx, "k", nil, func(ctx context.Context) ([]core.Release, error) {
				noteSearchAdmitted(ctx)
				close(started)
				<-release
				return []core.Release{{ID: "play"}}, nil
			})
		}()
		<-started
		var own atomic.Int32
		got := make(chan []core.Release, 1)
		go func() {
			out, _ := g.run(detailCtx(t.Context()), "k", nil, func(context.Context) ([]core.Release, error) {
				own.Add(1)
				return []core.Release{{ID: "own"}}, nil
			})
			got <- out
		}()
		synctest.Wait()
		close(release)
		<-playDone
		if out := <-got; len(out) != 1 || out[0].ID != "play" || own.Load() != 0 {
			t.Fatalf("background got %v with %d own requests", out, own.Load())
		}
	})
}

// Many Play searches following one admitted background request, while
// others start, stay race-free and each get one answer.
func TestPlayFollowsAdmittedBackgroundQueryConcurrently(t *testing.T) {
	g := searchFlights{followAdmitted: true}
	admitted, release := make(chan struct{}), make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, _ = g.run(detailCtx(t.Context()), "k", nil, func(ctx context.Context) ([]core.Release, error) {
			noteSearchAdmitted(ctx)
			close(admitted)
			<-release
			return []core.Release{{ID: "background"}}, nil
		})
	}()
	<-admitted
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, _ := playCtx(t.Context())
			out, err := g.run(ctx, "k", nil, func(context.Context) ([]core.Release, error) {
				return []core.Release{{ID: "own"}}, nil
			})
			if err != nil || len(out) != 1 {
				t.Errorf("play got %v, %v", out, err)
			}
		}()
	}
	close(release)
	wg.Wait()
}

// End to end through one client: Play's fresh search follows the detail
// page's fresh request already on the wire, so the indexer sees one request.
func TestPlayFollowsDetailRequestOnTheWire(t *testing.T) {
	forgetPrivate(t)
	var hits atomic.Int32
	first := make(chan struct{})
	release := make(chan struct{})
	srv := httptest.NewServer(newznabSearchHandler(func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) == 1 {
			close(first)
			<-release
		}
		fmt.Fprint(w, rssEnvelope(torrentItem("Film.2024.1080p.WEB-DL-GRP", "s", "0123456789abcdef0123456789abcdef01234567", false)))
	}))
	defer srv.Close()
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	cfg := testConfig(srv.URL)
	cfg.Protocol = "torrent"
	c := New(cfg, nil, Options{})
	req := core.SearchRequest{Type: core.TypeMovie, Title: "Film", Year: 2024, Fresh: true}

	bgDone := make(chan error, 1)
	go func() {
		_, err := c.Search(detailCtx(t.Context()), req)
		bgDone <- err
	}()
	select {
	case <-first:
	case <-time.After(5 * time.Second):
		t.Fatal("detail request did not reach the indexer")
	}
	ctx, joins := playCtx(t.Context())
	playDone := make(chan []core.Release, 1)
	go func() {
		rs, err := c.Search(ctx, req)
		if err != nil {
			t.Errorf("play search: %v", err)
		}
		playDone <- rs
	}()
	// Play reaches the running request well within this; had it sent its
	// own, the indexer would already have answered it.
	time.Sleep(300 * time.Millisecond)
	close(release)
	if err := <-bgDone; err != nil {
		t.Fatalf("detail search: %v", err)
	}
	if rs := <-playDone; len(rs) != 1 {
		t.Fatalf("play got %d releases", len(rs))
	}
	if n := hits.Load(); n != 1 {
		t.Fatalf("indexer saw %d search requests, want 1", n)
	}
	if joins.Count() != 1 {
		t.Fatalf("joins = %d, want 1", joins.Count())
	}
}
