package plex

import (
	"context"
	"net/http"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/braedonsaunders/ether/internal/frontend"
)

type liveWaitExperience struct {
	frontend.Experience
	calls atomic.Int64
}

func (e *liveWaitExperience) PublishedViews(ctx context.Context) ([]frontend.View, error) {
	views, err := e.Experience.PublishedViews(ctx)
	if err != nil {
		return nil, err
	}
	if views == nil {
		views = []frontend.View{{ID: "1", LibraryID: 1, Name: "Movies", Type: frontend.TypeMovie, Native: "movie"}}
	}
	for _, id := range []string{"7", "8", "9"} {
		views = append(views, frontend.View{ID: id, Name: "Live search", Type: frontend.TypeMovie, Native: "movie", KindKey: "remote", PluginID: "remote-" + id})
	}
	return views, nil
}

func (e *liveWaitExperience) LibraryItems(ctx context.Context, viewer *frontend.Viewer, device frontend.Device, id string, q frontend.ItemQuery) (frontend.Page, error) {
	if q.Filter.Query != "" && (id == "7" || id == "8" || id == "9") {
		e.calls.Add(1)
		if pending := frontend.SearchPendingFrom(ctx); pending != nil {
			pending.MarkLive(make(chan struct{}), time.Now(), nil)
		}
		return frontend.Page{}, nil
	}
	return e.Experience.LibraryItems(ctx, viewer, device, id, q)
}

func TestPlexLiveSearchUsesOneWaitForAllSections(t *testing.T) {
	for _, path := range []string{"/search", "/hubs/search", "/hubs/search/voice", "/library/search"} {
		t.Run(path, func(t *testing.T) {
			for _, tc := range []struct {
				query    string
				wantWait time.Duration
			}{
				{query: "Alien", wantWait: 0},
				{query: "missing-title", wantWait: time.Second},
			} {
				t.Run(tc.query, func(t *testing.T) {
					synctest.Test(t, func(t *testing.T) {
						var exp *liveWaitExperience
						f := newFixture(func(d *testServerDeps) {
							exp = &liveWaitExperience{Experience: d.experienceService()}
							d.Experience = exp
						})
						defer f.srv.Close()

						// All three lookups stay pending. The fake clock advances only
						// when the request blocks, so a per-section wait would add up.
						start := time.Now()
						// The search turn table outlives a synctest bubble, so each
						// case searches as its own client.
						rec := f.get(t, path+"?query="+tc.query, "Accept", "application/json", "X-Plex-Client-Identifier", t.Name())
						elapsed := time.Since(start)
						if rec.Code != http.StatusOK || exp.calls.Load() != 3 {
							t.Fatalf("status=%d plugin calls=%d, want status=200 and 3 calls, body=%s", rec.Code, exp.calls.Load(), rec.Body)
						}
						if elapsed != tc.wantWait {
							t.Fatalf("fake clock advanced %s, want %s", elapsed, tc.wantWait)
						}
					})
				})
			}
		})
	}
}
