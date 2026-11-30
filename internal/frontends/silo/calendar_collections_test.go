package silo

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/frontend/frontendtest"
	"github.com/braedonsaunders/ether/internal/frontend/kit/ids"
)

func TestCalendarV2WireAndMissingRouteProblem(t *testing.T) {
	v := &frontend.Viewer{ID: 7}
	episode, show := core.EpisodeKey(10, 2, 1), core.ShowKey(10)
	inst, err := (Frontend{MachineID: "calendar-test", Version: "0.3.29"}).Mount(context.Background(), frontend.Host{
		Identity: frontendtest.Identity{ResolveFunc: func(context.Context, string) (*frontend.Viewer, error) { return v, nil }},
		ReleaseCalendar: func(_ context.Context, got *frontend.Viewer, q frontend.ReleaseCalendarQuery) ([]frontend.ReleaseEvent, error) {
			if got.ID != v.ID || q.Start.Format(time.DateOnly) != "2026-11-01" || q.End.Format(time.DateOnly) != "2026-11-07" || q.Location.String() != "America/Toronto" {
				t.Fatalf("unexpected calendar query for %d: %+v", got.ID, q)
			}
			if q.Filter == "trending" {
				return nil, nil
			}
			return []frontend.ReleaseEvent{{Key: episode, Series: show, Type: "episode", Title: "Show", EpisodeTitle: "First", Season: 2, Episode: 1, Date: "2026-11-04", Watched: true, Badges: []string{"season_premiere"}}}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	call := func(path, profile string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.Header.Set("Authorization", "Bearer viewer")
		r.Header.Set("X-Profile-Id", profile)
		w := httptest.NewRecorder()
		inst.Handler().ServeHTTP(w, r)
		return w
	}
	week := "/api/v2/calendar?start=2026-11-01&end=2026-11-07&timezone=America%2FToronto"
	for _, filter := range []string{"following", "everything", "trending"} {
		res := call("/silo"+week+"&filter="+filter, "7")
		var body struct {
			Events []struct {
				Date  string
				Items []map[string]any
			}
		}
		if res.Code != 200 || json.Unmarshal(res.Body.Bytes(), &body) != nil || body.Events == nil {
			t.Fatalf("%s: %d %s", filter, res.Code, res.Body.String())
		}
		if filter == "trending" {
			if len(body.Events) != 0 {
				t.Fatalf("trending: %+v", body)
			}
			continue
		}
		if len(body.Events) != 1 || body.Events[0].Date != "2026-11-04" || len(body.Events[0].Items) != 1 {
			t.Fatalf("events: %+v", body)
		}
		item := body.Events[0].Items[0]
		if item["content_id"] != ids.RatingKeyGUID(episode) || item["series_id"] != ids.RatingKeyGUID(show) || item["watched"] != true || item["local_air_date"] != "2026-11-04" {
			t.Fatalf("event: %+v", item)
		}
	}
	for _, tt := range []struct {
		path, profile, body string
		code                int
	}{
		{week, "", "header.x-profile-id", 422},
		{week, "8", "Unauthorized", 401},
		{"/api/v2/calendar?start=2026-11-01&end=2026-12-02", "7", "the window cannot exceed 31 days", 422},
		{"/silo/api/v2/unsupported-feature", "7", "problems/not_found", 404},
		{"/api/v2/system/info", "", `"server_version":"0.3.29"`, 200},
	} {
		res := call(tt.path, tt.profile)
		if res.Code != tt.code || !strings.Contains(res.Body.String(), tt.body) {
			t.Fatalf("%s: %d %s", tt.path, res.Code, res.Body.String())
		}
	}
}

type collectionTestExperience struct {
	frontendtest.Experience
	col frontend.Collection
}

func (e collectionTestExperience) PersonalCollectionList(context.Context, *frontend.Viewer, int) ([]frontend.Collection, bool, error) {
	return []frontend.Collection{e.col}, false, nil
}

func (e collectionTestExperience) CollectionRead(_ context.Context, viewer *frontend.Viewer, key frontend.RatingKey, personal bool) (frontend.Collection, error) {
	if key != e.col.Key || !personal || viewer.ID != e.col.OwnerUserID {
		return frontend.Collection{}, frontend.ErrNotFound
	}
	return e.col, nil
}

func (e collectionTestExperience) CollectionReadItems(ctx context.Context, viewer *frontend.Viewer, key frontend.RatingKey, personal bool, after int64, offset, limit int) (frontend.CollectionCardPage, error) {
	c, err := e.CollectionRead(ctx, viewer, key, personal)
	if err != nil {
		return frontend.CollectionCardPage{}, err
	}
	return frontend.CollectionCardPage{
		Collection: c, Revision: "r1", More: offset == 0, Next: after + 1, Consumed: 1,
		Titles: []frontend.Title{{Key: core.MovieKey(int64(offset + 1)), Type: core.TypeMovie, Title: "Movie"}},
	}, nil
}

func TestPersonalCollectionCatalogContinuation(t *testing.T) {
	v := &frontend.Viewer{ID: 7}
	c := frontend.Collection{Key: core.SmartKey(42), Title: "Private list", ChildCount: 2, OwnerUserID: 7}
	inst, err := (Frontend{MachineID: "collection-test"}).Mount(context.Background(), frontend.Host{
		Identity:   frontendtest.Identity{ResolveFunc: func(context.Context, string) (*frontend.Viewer, error) { return v, nil }},
		Experience: collectionTestExperience{col: c},
	})
	if err != nil {
		t.Fatal(err)
	}
	call := func(path string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, "/api/v2"+path, nil)
		r.Header.Set("Authorization", "Bearer viewer")
		r.Header.Set("X-Profile-Id", "7")
		w := httptest.NewRecorder()
		inst.Handler().ServeHTTP(w, r)
		return w
	}
	id := ids.RatingKeyGUID(c.Key)
	for _, tt := range []struct{ path, body string }{
		{"/collections/capabilities", `"login_sharing":false`},
		{"/collections", `"groups":[]`},
		{"/collections/" + id, `"creator_profile_id":"7"`},
		{"/collections/" + id + "/items", `"media_item_id":"` + ids.RatingKeyGUID(core.MovieKey(1)) + `"`},
	} {
		res := call(tt.path)
		if res.Code != 200 || !strings.Contains(res.Body.String(), tt.body) {
			t.Fatalf("%s: %d %s", tt.path, res.Code, res.Body.String())
		}
	}
	if detail := call("/collections/" + id); detail.Header().Get("ETag") == "" {
		t.Fatalf("missing ETag: %s", detail.Body.String())
	}
	path := "/catalog?source=user_collection&collection_id=" + id + "&limit=1"
	first := call(path)
	var body struct {
		Page struct {
			Next string `json:"next_cursor"`
		}
	}
	if first.Code != 200 || json.Unmarshal(first.Body.Bytes(), &body) != nil || body.Page.Next == "" {
		t.Fatalf("first page: %d %s", first.Code, first.Body.String())
	}
	next := call(path + "&cursor=" + body.Page.Next)
	if next.Code != 200 || !strings.Contains(next.Body.String(), ids.RatingKeyGUID(core.MovieKey(2))) || !strings.Contains(next.Body.String(), `"has_more":false`) {
		t.Fatalf("second page: %d %s", next.Code, next.Body.String())
	}
	if res := call(strings.Replace(path, "user_collection", "library_collection", 1)); res.Code != 404 {
		t.Fatalf("private collection leaked into shared catalog: %d %s", res.Code, res.Body.String())
	}
}
