package catalog

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

func TestManualTitleIdentityRestores(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	db, err := store.Open(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	c, err := New(db, nil, config.Catalog{}, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	in := ManualTitleInput{Type: "other", Title: "Family archive", Year: 1999}
	title, err := c.CreateManualTitle(ctx, in, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !title.Key.Allocated() || title.ContentRating != "Unrated" || !title.IsReleased(time.Now()) {
		t.Fatalf("unexpected manual title: %+v", title)
	}
	var dump bytes.Buffer
	if err := store.ExportLogical(ctx, db, &dump); err != nil {
		t.Fatal(err)
	}
	assertStored := func(c *Catalog) {
		t.Helper()
		got, err := c.Get(ctx, title.Key)
		if err != nil || got.Key != title.Key || got.ManualType != "other" || got.Title != in.Title || got.Year != in.Year {
			t.Fatalf("stored title: %+v, %v", got, err)
		}
		page, err := c.Browse(ctx, core.BrowseQuery{Filter: core.Filter{Type: core.TypeMovie}, Limit: 8})
		if err != nil || len(page.Items) != 1 || page.Items[0].Key != title.Key {
			t.Fatalf("browse: %+v, %v", page, err)
		}
		restricted, err := c.Browse(ctx, core.BrowseQuery{Filter: core.Filter{Type: core.TypeMovie, MaxContentRating: "PG"}, Limit: 8})
		if err != nil || len(restricted.Items) != 0 {
			t.Fatalf("restricted browse: %+v, %v", restricted, err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := store.Open(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	restarted, err := New(reopened, nil, config.Catalog{}, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	assertStored(restarted)
	for _, dialect := range []store.Dialect{store.SQLite, store.Postgres} {
		t.Run(string(dialect), func(t *testing.T) {
			target, err := store.Open(ctx, t.TempDir())
			if dialect == store.Postgres {
				if err == nil {
					target.Close()
				}
				dsn := os.Getenv(store.TestPostgresEnv)
				if dsn == "" {
					t.Skip("PostgreSQL is not configured")
				}
				target, err = store.OpenTestPostgres(ctx, dsn)
			}
			if err != nil {
				t.Fatal(err)
			}
			defer target.Close()
			if err := store.ImportLogical(ctx, target, bytes.NewReader(dump.Bytes())); err != nil {
				t.Fatal(err)
			}
			restored, err := New(target, nil, config.Catalog{}, slog.Default())
			if err != nil {
				t.Fatal(err)
			}
			assertStored(restored)
			next, err := restored.CreateManualTitle(ctx, in, nil)
			if err != nil || next.Key == title.Key {
				t.Fatalf("identity reused: %+v, %v", next, err)
			}
		})
	}
}

func TestManualTitleLockSurvivesProviderRefresh(t *testing.T) {
	ctx := context.Background()
	db := store.OpenTest(t)
	c, err := New(db, nil, config.Catalog{}, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	key := core.MovieKey(77)
	title := core.Title{Key: key, Type: core.TypeMovie, Title: "Source title", Summary: "Source summary", Released: time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)}
	opts := upsertOpts{detail: true, browsable: true, replaceMetadata: true}
	if err := c.upsert(ctx, title, opts); err != nil {
		t.Fatal(err)
	}
	edit := TitleEdit{Fields: map[string]json.RawMessage{"title": json.RawMessage(`"Owner title"`)}}
	if err := c.EditTitle(ctx, key, edit); err != nil {
		t.Fatal(err)
	}
	title.Title, title.Summary = "Updated source title", "Updated source summary"
	if err := c.upsert(ctx, title, opts); err != nil {
		t.Fatal(err)
	}
	got, err := c.Get(ctx, key)
	if err != nil || got.Title != "Owner title" || got.Summary != title.Summary {
		t.Fatalf("after refresh: %+v, %v", got, err)
	}
	if err := c.EditTitle(ctx, key, TitleEdit{Reset: []string{"title"}}); err != nil {
		t.Fatal(err)
	}
	got, err = c.Get(ctx, key)
	if err != nil || got.Title != title.Title {
		t.Fatalf("after reset: %+v, %v", got, err)
	}
}
