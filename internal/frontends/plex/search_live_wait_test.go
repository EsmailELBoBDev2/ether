package plex

import (
	"context"
	"net/http"
	"sync/atomic"
	"testing"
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
	var exp *liveWaitExperience
	f := newFixture(func(d *testServerDeps) {
		exp = &liveWaitExperience{Experience: d.experienceService()}
		d.Experience = exp
	})
	defer f.srv.Close()

	for _, path := range []string{"/search?query=", "/hubs/search?query=", "/hubs/search/voice?query=", "/library/search?query="} {
		t.Run(path, func(t *testing.T) {
			for _, tc := range []struct {
				query string
				min   time.Duration
				max   time.Duration
			}{
				{"Alien", 0, 850 * time.Millisecond},
				{"missing-title", 900 * time.Millisecond, 1700 * time.Millisecond},
			} {
				exp.calls.Store(0)
				start := time.Now()
				rec := f.get(t, path+tc.query, jsonAccept...)
				elapsed := time.Since(start)
				if rec.Code != http.StatusOK || exp.calls.Load() != 3 {
					t.Fatalf("%s: status=%d plugin calls=%d, body=%s", tc.query, rec.Code, exp.calls.Load(), rec.Body)
				}
				if elapsed < tc.min || elapsed > tc.max {
					t.Fatalf("%s: wait %v outside [%v, %v]", tc.query, elapsed, tc.min, tc.max)
				}
			}
		})
	}
}
