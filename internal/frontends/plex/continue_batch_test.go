package plex

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/catalog"
	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/reqmemo"
	"github.com/braedonsaunders/ether/internal/safety"
	"github.com/braedonsaunders/ether/internal/store"
)

// A cold mirror must not load and hydrate each history candidate's show
// individually just to check the selected episode's inherited policy.
func TestContinueColdSeriesQueries(t *testing.T) {
	for _, count := range []int{1, 13} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			db := store.OpenTest(t)
			c, err := catalog.New(db, nil, config.Catalog{}, nil, catalog.WithNow(func() time.Time { return fixedNow }))
			if err != nil {
				t.Fatal(err)
			}
			f := newFixture(func(d *testServerDeps) { d.Catalog = c })
			defer f.srv.Close()
			history := &completedEpisodeState{fakeState: f.state}
			f.srv.setState(history)
			for id := int64(1); id <= int64(count); id++ {
				titles := []core.Title{
					{Key: core.ShowKey(id), Type: core.TypeShow, Title: "Series", Released: fixedNow.Add(-48 * time.Hour), ChildCount: 1},
					{Key: core.SeasonKey(id, 1), Type: core.TypeSeason, ShowKey: core.ShowKey(id), Season: 1, Title: "Season", Released: fixedNow.Add(-48 * time.Hour), ChildCount: 2},
				}
				for ep := 1; ep <= 2; ep++ {
					titles = append(titles, core.Title{Key: core.EpisodeKey(id, 1, ep), Type: core.TypeEpisode, ShowKey: core.ShowKey(id), Season: 1, Episode: ep, Title: "Episode", Released: fixedNow.Add(-24 * time.Hour)})
				}
				for _, title := range titles {
					if title.Type == core.TypeShow && id == 1 {
						title.Keywords = []string{"blocked"}
					}
					if err := c.UpsertTitle(context.Background(), title, true); err != nil {
						t.Fatal(err)
					}
				}
				f.state.set(ownerUser.ID, ws(core.EpisodeKey(id, 1, 1), 0, 1))
				history.entries = append(history.entries, core.HistoryEntry{Key: core.EpisodeKey(id, 1, 1), ViewedAt: fixedNow, Completed: true})
			}
			// Mark the mirrored seasons detailed, as in the g0 fixture. No
			// provider refresh or missing-season fallback is involved.
			if _, err := db.ExecContext(context.Background(), `UPDATE catalog_titles SET detail=1,detail_at=?,fetched_at=?`, fixedNow.Unix(), fixedNow.Unix()); err != nil {
				t.Fatal(err)
			}
			// Each phase starts with a cold minute cache. A different viewer
			// and a completed next episode must still receive current state.
			for phase := 0; phase < 4; phase++ {
				viewer := ownerUser
				if phase == 1 {
					viewer.ID = ownerUser.ID + 100
					for id := int64(1); id <= int64(count); id++ {
						f.state.set(viewer.ID, ws(core.EpisodeKey(id, 1, 1), 0, 1))
					}
				}
				want := count
				if phase == 2 {
					f.state.set(viewer.ID, ws(core.EpisodeKey(1, 1, 2), 0, 1))
					want--
				}
				if phase == 3 {
					viewer.ID = ownerUser.ID + 100
					viewer.IsOwner = false
					f.srv.setTestPolicy(keywordPolicy{blocked: "blocked"})
					want--
				}
				at := fixedNow.Add(time.Duration(phase) * time.Minute)
				c.SetNow(func() time.Time { return at })
				ctx, stats := store.WithQueryStats(reqmemo.With(context.Background()))
				selector := f.srv.continueExperience(&Request{User: &viewer})
				items, _, _ := selector.Shelf(ctx, &viewer, "", 20)
				if len(items) != want {
					t.Fatalf("phase %d: got %d items, want %d", phase, len(items), want)
				}
				for _, item := range items {
					if phase == 3 && item.ShowKey == core.ShowKey(1) {
						t.Fatal("prefetched series bypassed inherited policy")
					}
					if item.Episode != 2 {
						t.Fatalf("wrong next episode: %+v", item)
					}
				}
				t.Logf("cold shows=%d phase=%d queries=%d rows=%d", count, phase, stats.Queries(), stats.Rows())
				if stats.Queries() > 24 {
					t.Fatalf("per-series query work returned: %d statements", stats.Queries())
				}
			}
		})
	}
}

type recordingOnDeckVersionPreloader struct {
	testEditions
	pages [][]string
}

func (p *recordingOnDeckVersionPreloader) WithOnDeckVersionCandidates(ctx context.Context, titles []core.Title) context.Context {
	keys := make([]string, 0, len(titles))
	for _, title := range titles {
		keys = append(keys, title.Key.String())
	}
	p.pages = append(p.pages, keys)
	return ctx
}

func TestProgressShelvesBatchInheritedShareLabels(t *testing.T) {
	db := store.OpenTest(t)
	cat, err := catalog.New(db, nil, config.Catalog{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cat.Close)
	policy, err := safety.New(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	policy.SetOwnerTags(cat)
	filter := "label!=Hidden"
	policy.SetPlexShare(func(u *core.User) safety.PlexShare {
		if u.ID == friendUser.ID {
			return safety.PlexShare{FilterTelevision: filter}
		}
		return safety.PlexShare{}
	})
	f := newFixture(func(d *testServerDeps) { setDepsPolicy(d, policy) })
	defer f.srv.Close()
	versions := &recordingOnDeckVersionPreloader{testEditions: testEditions{src: &fakeVariantResolver{}}}
	f.srv.setVariants(versions)
	var allowed []string
	for i, label := range []string{"Revoked", "Visible", "Visible", "Visible", "Hidden"} {
		id := int64(i + 200)
		show := core.Title{Key: core.ShowKey(id), Type: core.TypeShow, Title: "Series", CollectionName: label}
		episode := core.Title{
			Key: core.EpisodeKey(id, 1, 1), Type: core.TypeEpisode, ShowKey: show.Key,
			Title: "Episode", Season: 1, Episode: 1, Released: fixedNow.Add(-24 * time.Hour), Runtime: time.Hour,
		}
		f.catalog.titles[show.Key] = show
		f.catalog.titles[episode.Key] = episode
		state := ws(episode.Key, 60_000, 0)
		state.LastViewedAt = fixedNow.Add(-time.Duration(i) * time.Minute)
		f.state.set(friendUser.ID, state)
		if label != "Hidden" {
			allowed = append(allowed, episode.Key.String())
		}
	}
	for _, phase := range []struct {
		filter string
		keys   []string
	}{{filter, allowed}, {"label!=Hidden,Revoked", allowed[1:]}} {
		filter = phase.filter
		for _, path := range []string{"/hubs/continueWatching", "/hubs/continueWatching/items", "/library/onDeck", "/hubs/home/onDeck"} {
			t.Run(filter+"/"+path, func(t *testing.T) {
				versions.pages = nil
				ctx, stats := store.WithQueryStats(t.Context())
				stats.TrackAllStatements()
				req := httptest.NewRequest(http.MethodGet, path, nil).WithContext(ctx)
				req.Header.Set("X-Plex-Token", friendToken)
				req.Header.Set("Accept", "application/json")
				out := httptest.NewRecorder()
				f.srv.ServeHTTP(out, req)
				if out.Code != http.StatusOK {
					t.Fatalf("status %d, body %s", out.Code, out.Body)
				}
				page := decodeJSON(t, out)
				if path == "/hubs/continueWatching" {
					page = page["Hub"].([]any)[0].(map[string]any)
				}
				rows, _ := page["Metadata"].([]any)
				var keys []string
				for _, row := range rows {
					item := row.(map[string]any)
					keys = append(keys, item["ratingKey"].(string))
					if item["viewOffset"] != float64(60_000) {
						t.Fatalf("resume position changed: %v", item)
					}
				}
				if !slices.Equal(keys, phase.keys) {
					t.Fatalf("got %v, want %v", keys, phase.keys)
				}
				switch path {
				case "/library/onDeck", "/hubs/home/onDeck":
					if len(versions.pages) != 1 || !slices.Equal(versions.pages[0], phase.keys) {
						t.Fatalf("saved version preload saw %v, want one admitted page %v", versions.pages, phase.keys)
					}
				default:
					if len(versions.pages) != 0 {
						t.Fatalf("unexpected On Deck preload: %v", versions.pages)
					}
				}
				var batches int64
				for _, stmt := range stats.Statements() {
					if !strings.Contains(stmt.SQL, "catalog_owner_tags") {
						continue
					}
					if strings.Contains(stmt.SQL, "AS show_key) facts") {
						t.Errorf("read share labels one title at a time (%d statements): %s", stmt.Count, stmt.SQL)
					}
					if strings.HasPrefix(stmt.SQL, "WITH facts(name,title_key,show_key) AS (") {
						batches += stmt.Count
					}
				}
				if batches < 1 || batches > 2 {
					t.Fatalf("share label batch reads = %d, want 1 or 2", batches)
				}
			})
		}
	}
}
