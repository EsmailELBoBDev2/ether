package app

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend/kit/ids"
	"github.com/braedonsaunders/ether/internal/identity"
	"github.com/braedonsaunders/ether/internal/plextv"
)

func TestMediaBrowserDeepEpisodePaging(t *testing.T) {
	a := setupTestApp(t, true)
	ctx := t.Context()
	if err := a.users.SetOwner(ctx, plextv.Account{ID: 42, Username: "owner"}, "test-owner"); err != nil {
		t.Fatal(err)
	}
	owner, err := a.users.Owner(ctx)
	if err != nil {
		t.Fatal(err)
	}
	local, err := identity.NewLocal(a.db)
	if err != nil {
		t.Fatal(err)
	}
	kidID, err := local.CreateViewer(ctx, "kid", "password-1234")
	if err != nil {
		t.Fatal(err)
	}
	if err := a.users.RefreshViewers(ctx); err != nil {
		t.Fatal(err)
	}
	kid, err := a.users.ActiveUser(ctx, kidID)
	if err != nil {
		t.Fatal(err)
	}
	kid.MaxContentRating = "PG"
	if err := a.users.UpdateUser(ctx, *kid); err != nil {
		t.Fatal(err)
	}
	grants, err := identity.NewGrants(a.db, a.users, time.Hour, nil)
	if err != nil {
		t.Fatal(err)
	}

	const seriesCount, seasonCount, episodeCount = 465, 4, 6
	const perSeries = seasonCount * episodeCount
	const titleSplit = 417 * perSeries // The page at 10000 crosses this boundary.
	released := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	titles := make([]core.Title, 0, seriesCount*(1+seasonCount+perSeries))
	keys := make([]core.RatingKey, 0, seriesCount*perSeries)
	for series := int64(1); series <= seriesCount; series++ {
		show := core.ShowKey(series)
		rating := "TV-G"
		name := "Fixture episode A"
		if series > titleSplit/perSeries {
			name = "Fixture episode B"
		}
		if series == 1 {
			rating = "TV-MA"
		}
		titles = append(titles, core.Title{
			Key: show, Type: core.TypeShow, IDs: core.IDs{TMDB: series}, Title: "Fixture series",
			ContentRating: rating, Released: released, LastAirDate: released, ChildCount: seasonCount, LeafCount: perSeries,
		})
		for season := 1; season <= seasonCount; season++ {
			titles = append(titles, core.Title{
				Key: core.SeasonKey(series, season), Type: core.TypeSeason, ShowKey: show,
				Title: "Fixture season", Season: season, ChildCount: episodeCount, Released: released,
			})
			for episode := 1; episode <= episodeCount; episode++ {
				key := core.EpisodeKey(series, season, episode)
				keys = append(keys, key)
				titles = append(titles, core.Title{
					Key: key, Type: core.TypeEpisode, ShowKey: show, Title: name,
					Season: season, Episode: episode, Released: released, ContentRating: rating,
				})
			}
		}
	}
	if err := a.catalog.UpsertDetailedTitles(ctx, titles); err != nil {
		t.Fatal(err)
	}

	reversedKeys := slices.Clone(keys)
	slices.Reverse(reversedKeys)
	descTitleKeys := append(slices.Clone(keys[titleSplit:]), keys[perSeries:titleSplit]...)
	tvView, _ := ids.GUID(ids.View, 2)
	for _, protocol := range []core.Protocol{"jellyfin", "emby"} {
		t.Run(string(protocol), func(t *testing.T) {
			inst, err := a.frontends.registry.Mount(ctx, protocol)
			if err != nil {
				t.Fatal(err)
			}
			defer a.frontends.registry.Unmount(ctx, protocol)
			handler := inst.Handler()

			for _, tc := range []struct {
				name, types, sort string
				viewer            int64
				want              []core.RatingKey
			}{
				{"unrestricted", "Episode", "", owner.ID, keys},
				{"restricted", "Episode", "", kidID, keys[perSeries:]},
				{"mixed TV view", "Movie,Episode", "", owner.ID, keys},
				{"title", "Episode", "&SortBy=SortName", owner.ID, keys},
				{"series then title desc", "Episode", "&SortBy=SeriesSortName,SortName&SortOrder=Descending", kidID, descTitleKeys},
				{"added desc", "Episode", "&SortBy=DateCreated&SortOrder=Descending", owner.ID, keys},
				{"release asc", "Episode", "&SortBy=PremiereDate", owner.ID, reversedKeys},
				{"release desc", "Episode", "&SortBy=PremiereDate&SortOrder=Descending", owner.ID, keys},
				{"rating", "Episode", "&SortBy=CommunityRating", owner.ID, keys},
				{"runtime desc", "Episode", "&SortBy=Runtime&SortOrder=Descending", owner.ID, keys},
				{"popularity desc", "Episode", "&SortBy=Popularity&SortOrder=Descending", owner.ID, keys},
				{"index desc", "Episode", "&SortBy=IndexNumber&SortOrder=Descending", owner.ID, reversedKeys},
				{"history", "Episode", "&SortBy=DatePlayed", owner.ID, keys},
			} {
				t.Run(tc.name, func(t *testing.T) {
					token, err := grants.Issue(ctx, tc.viewer, nil, string(protocol), core.Device{ID: "deep-paging"})
					if err != nil {
						t.Fatal(err)
					}
					uid, _ := ids.GUID(ids.User, tc.viewer)
					path := fmt.Sprintf("/Users/%s/Items?ParentId=%s&IncludeItemTypes=%s&Recursive=true", uid, tvView, tc.types)
					assertDeepEpisodePages(t, handler, path+tc.sort, token, protocol, tc.want)
				})
			}
		})
	}
}

func assertDeepEpisodePages(t *testing.T, handler http.Handler, path, token string, protocol core.Protocol, want []core.RatingKey) {
	t.Helper()
	const limit = 10
	// Start each run with a cold jump, then check adjacent pages on either
	// side of the old clamp and all the way through the partial final page.
	tail := (len(want) - 1) / limit * limit
	offsets := []int{0, 10000 - limit, 10000, 10000 + limit, tail - limit, tail, tail + limit}
	seen := make(map[core.RatingKey]bool)
	for _, offset := range offsets {
		r := httptest.NewRequest(http.MethodGet, fmt.Sprintf("%s&Limit=%d&StartIndex=%d", path, limit, offset), nil)
		r.RemoteAddr = "192.0.2.20:1234"
		r.Header.Set("Authorization", `MediaBrowser Client="TV", DeviceId="deep-paging", Token="`+token+`"`)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("offset %d: HTTP %d: %s", offset, w.Code, w.Body)
		}
		var page struct {
			Items            []struct{ ID string }
			TotalRecordCount int
			StartIndex       int
		}
		if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil {
			t.Fatalf("offset %d: %v", offset, err)
		}
		total := page.TotalRecordCount
		if total != len(want) {
			t.Fatalf("offset %d: TotalRecordCount = %d, want %d", offset, total, len(want))
		}
		if protocol == "jellyfin" && page.StartIndex != offset {
			t.Fatalf("offset %d: returned StartIndex %d", offset, page.StartIndex)
		}
		if n := min(limit, max(0, total-offset)); len(page.Items) != n {
			t.Fatalf("offset %d: got %d items, want %d", offset, len(page.Items), n)
		}
		for index, item := range page.Items {
			key, err := ids.ParseRatingKeyGUID(item.ID)
			if err != nil {
				t.Fatalf("offset %d: invalid item ID %q: %v", offset, item.ID, err)
			}
			if seen[key] {
				t.Fatalf("offset %d: repeated episode %s", offset, key)
			}
			if expected := want[offset+index]; key != expected {
				t.Fatalf("offset %d item %d: episode %s, want %s", offset, index, key, expected)
			}
			seen[key] = true
		}
	}
}
