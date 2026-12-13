package silo

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/catalog"
	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/experience"
	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/frontend/frontendtest"
	"github.com/braedonsaunders/ether/internal/frontend/kit/ids"
	"github.com/braedonsaunders/ether/internal/store"
)

func TestSeasonEpisodesPageInsteadOfRefusing(t *testing.T) {
	ctx := context.Background()
	viewer := &frontend.Viewer{ID: 7, IsOwner: true}
	show := core.ShowKey(91759)
	db := store.OpenTest(t)
	now := time.Now()
	c, err := catalog.New(db, nil, config.Catalog{}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	parent := core.Title{Key: show, Type: core.TypeShow, Title: "Long-running show"}
	service := experience.NewDirectService(experience.ServiceDeps{
		Active: func(context.Context, int64) (*core.User, error) { return viewer, nil },
		Get:    func(context.Context, *core.User, core.RatingKey) (*core.Title, error) { return &parent, nil },
		SeasonEpisodes: func(ctx context.Context, _ *core.User, key core.RatingKey, season, offset, limit int) (core.Page, bool, error) {
			page, err := c.SeasonEpisodePage(ctx, key, season, offset, limit)
			return page, true, err
		},
		Visibility: experience.Visibility{
			SectionFor: func(core.MediaType) (int, bool) { return 1, true },
			GetTitle:   func(context.Context, core.RatingKey) (*core.Title, error) { return &parent, nil },
		},
	})
	exp := frontendtest.Experience{ChildrenFunc: service.Children}
	inst, err := (Frontend{MachineID: "test"}).Mount(ctx, frontend.Host{
		Identity:   testDeviceIdentity(frontendtest.Identity{ResolveFunc: func(context.Context, string) (*frontend.Viewer, error) { return viewer, nil }}, viewer),
		Experience: exp,
	})
	if err != nil {
		t.Fatal(err)
	}
	call := func(raw string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, raw, nil)
		r.Header.Set("Authorization", "Bearer grant")
		r.Header.Set("X-Silo-Device-Id", "tv")
		w := httptest.NewRecorder()
		inst.Handler().ServeHTTP(w, r)
		return w
	}
	type collection struct {
		Items []struct {
			Season  int `json:"season_number"`
			Episode int `json:"episode_number"`
		} `json:"items"`
		Page *struct {
			More   bool   `json:"has_more"`
			Cursor string `json:"next_cursor"`
		} `json:"page"`
	}
	read := func(t *testing.T, path string) collection {
		t.Helper()
		w := call(path)
		var body collection
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &body) != nil {
			t.Fatalf("season response %d: %s", w.Code, w.Body.String())
		}
		return body
	}
	for i, count := range []int{60, 150, 1100} {
		season := i + 1
		for episode := 1; episode <= count; episode++ {
			_, err := db.Exec(`INSERT INTO catalog_titles(key,type,show_key,show_tmdb,season,episode,title,released_ts,adult,detail,detail_at) VALUES(?,'episode',?,?,?,?,?,?,0,1,?)`,
				core.EpisodeKey(91759, season, episode), show, 91759, season, episode, "Lo and Behold", now.Add(-time.Hour).Unix(), now.Unix())
			if err != nil {
				t.Fatal(err)
			}
		}
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			path := fmt.Sprintf("/api/v2/catalog/series/%s/seasons/%d/episodes", ids.RatingKeyGUID(show), season)
			first := read(t, path)
			if len(first.Items) != count || first.Page != nil {
				t.Errorf("default response contains %d/%d episodes, page %+v", len(first.Items), count, first.Page)
			}
			for i, item := range first.Items {
				if item.Season != season || item.Episode != i+1 {
					t.Fatalf("unexpected item %+v at %d", item, i)
				}
			}
			paged := read(t, path+"?limit=50")
			if len(paged.Items) != 50 || paged.Page == nil || !paged.Page.More || paged.Page.Cursor == "" {
				t.Fatalf("explicit page contains %d items, page %+v", len(paged.Items), paged.Page)
			}
			next := read(t, path+"?cursor="+paged.Page.Cursor)
			if len(next.Items) != min(count-50, 50) || next.Items[0].Episode != 51 {
				t.Fatalf("incorrect cursor continuation: %+v", next)
			}
			if count == 1100 {
				last := read(t, path+"?cursor=1000&limit=100")
				if len(last.Items) != 100 || last.Items[99].Episode != 1100 || last.Page == nil || last.Page.More {
					t.Fatalf("incorrect last page: %+v", last)
				}
			}
			for _, query := range []string{"?limit=1000", "?cursor=nope"} {
				if w := call(path + query); w.Code != 400 {
					t.Errorf("%s returned %d", query, w.Code)
				}
			}
		})
	}
}

func TestSeasonPageNeverSubstitutesAnotherSeason(t *testing.T) {
	viewer := &frontend.Viewer{ID: 7}
	show := frontend.RatingKey(core.ShowKey(91759))
	id := ids.RatingKeyGUID(show)
	mount := func(children frontendtest.Experience) http.Handler {
		t.Helper()
		inst, err := (Frontend{MachineID: "test"}).Mount(context.Background(), frontend.Host{
			Identity:   testDeviceIdentity(frontendtest.Identity{ResolveFunc: func(context.Context, string) (*frontend.Viewer, error) { return viewer, nil }}, viewer),
			Experience: children,
		})
		if err != nil {
			t.Fatal(err)
		}
		return inst.Handler()
	}
	call := func(h http.Handler, raw string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, raw, nil)
		r.Header.Set("Authorization", "Bearer grant")
		r.Header.Set("X-Silo-Device-Id", "tv")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	foreign := mount(frontendtest.Experience{ChildrenFunc: func(context.Context, *frontend.Viewer, frontend.Device, frontend.RatingKey, frontend.ItemQuery) (core.Page, error) {
		return core.Page{Items: []core.Title{{Key: core.EpisodeKey(91759, 11, 1), Type: core.TypeEpisode, Season: 11, Episode: 1, Title: "Later"}}, Total: 102}, nil
	}})
	wrong := call(foreign, "/api/v2/catalog/series/"+id+"/seasons/1/episodes")
	if wrong.Code != 200 || !strings.Contains(wrong.Body.String(), `"items":[]`) || strings.Contains(wrong.Body.String(), "Later") {
		t.Fatalf("foreign season %d %s", wrong.Code, wrong.Body.String())
	}
	failed := mount(frontendtest.Experience{ChildrenFunc: func(context.Context, *frontend.Viewer, frontend.Device, frontend.RatingKey, frontend.ItemQuery) (core.Page, error) {
		return core.Page{}, errors.New("season unavailable")
	}})
	down := call(failed, "/api/v2/catalog/series/"+id+"/seasons/1/episodes")
	if down.Code != 200 || !strings.Contains(down.Body.String(), `"items":[]`) {
		t.Fatalf("failed season %d %s", down.Code, down.Body.String())
	}
}

func TestSeasonEpisodeCountAndStills(t *testing.T) {
	viewer := &frontend.Viewer{ID: 7}
	show := frontend.RatingKey(core.ShowKey(91759))
	season := core.Title{Key: core.SeasonKey(91759, 1), Type: core.TypeSeason, Season: 1, Title: "Season 1", ChildCount: 7, LeafCount: 0}
	episode := core.Title{Key: core.EpisodeKey(91759, 1, 1), Type: core.TypeEpisode, Season: 1, Episode: 1, Title: "Street", StillPath: "/still.jpg"}
	exp := frontendtest.Experience{ChildrenFunc: func(_ context.Context, _ *frontend.Viewer, _ frontend.Device, _ frontend.RatingKey, q frontend.ItemQuery) (core.Page, error) {
		if q.Season != nil {
			return core.Page{Items: []core.Title{episode}, Total: 1}, nil
		}
		return core.Page{Items: []core.Title{season}, Total: 1}, nil
	}, UserDataFunc: func(context.Context, *frontend.Viewer, []frontend.RatingKey) (map[frontend.RatingKey]frontend.WatchStatus, error) {
		return map[frontend.RatingKey]frontend.WatchStatus{}, nil
	}}
	grants := pageImageSigner{sign: func(_ context.Context, req frontend.ImagePageRequest) ([]frontend.ImageBatchItem, error) {
		if len(req.Titles) != 1 || req.Titles[0].Key != episode.Key {
			return nil, nil
		}
		for _, kind := range req.Kinds {
			if kind == frontend.ImageStill {
				return []frontend.ImageBatchItem{{Item: episode.Key, Authoritative: true, Images: []frontend.GrantedImage{{Image: frontend.Image{Kind: frontend.ImageStill, Path: "/still.jpg"}, Secret: "still-token"}}}}, nil
			}
		}
		t.Fatal("episode card did not request a still")
		return nil, nil
	}}
	inst, err := (Frontend{MachineID: "test"}).Mount(context.Background(), frontend.Host{
		Identity:    testDeviceIdentity(frontendtest.Identity{ResolveFunc: func(context.Context, string) (*frontend.Viewer, error) { return viewer, nil }}, viewer),
		Experience:  exp,
		ImageGrants: grants,
	})
	if err != nil {
		t.Fatal(err)
	}
	id := ids.RatingKeyGUID(show)
	call := func(raw string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, raw, nil)
		r.Header.Set("Authorization", "Bearer grant")
		r.Header.Set("X-Silo-Device-Id", "tv")
		w := httptest.NewRecorder()
		inst.Handler().ServeHTTP(w, r)
		return w
	}
	seasons := call("/api/v2/catalog/series/" + id + "/seasons")
	if seasons.Code != 200 || !strings.Contains(seasons.Body.String(), `"episode_count":7`) {
		t.Fatalf("seasons %d %s", seasons.Code, seasons.Body.String())
	}
	episodes := call("/api/v2/catalog/series/" + id + "/seasons/1/episodes")
	if episodes.Code != 200 || !strings.Contains(episodes.Body.String(), `"still_url":"/api/v2/images/still-token"`) || !strings.Contains(episodes.Body.String(), `"poster_url":"/api/v2/images/still-token"`) || !strings.Contains(episodes.Body.String(), `"poster_is_episode_still":true`) {
		t.Fatalf("episodes %d %s", episodes.Code, episodes.Body.String())
	}
}

func TestSiloYearIsNotTheTheatricalDateAdded(t *testing.T) {
	item := titleDTO(frontend.Title{
		Key: core.MovieKey(289), Type: "movie", Title: "Casablanca", Year: 1942,
		Released: time.Date(1943, 1, 15, 0, 0, 0, 0, time.UTC),
	}, frontend.WatchStatus{})
	if item["year"] != 1942 || item["release_date"] != "1943-01-15" {
		t.Fatalf("year %v release %v", item["year"], item["release_date"])
	}
}
