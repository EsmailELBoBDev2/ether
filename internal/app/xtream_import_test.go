package app

import (
	"context"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/catalog"
	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

func TestPostgresConcurrentXtreamIDImports(t *testing.T) {
	dsn := os.Getenv(store.TestPostgresEnv)
	if dsn == "" {
		t.Skip("requires PostgreSQL")
	}
	const writers, rangeSize, stride = 16, 300, 150
	const total = (writers-1)*stride + rangeSize
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	db, err := store.OpenTestPostgres(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	db.SetMaxOpenConns(writers)
	db.SetMaxIdleConns(writers)
	c, err := catalog.New(db, nil, config.Catalog{}, nil, catalog.WithStartupContext(ctx))
	if err != nil {
		t.Fatal(err)
	}

	cast := make([]core.Person, 20)
	for i := range cast {
		cast[i] = core.Person{TMDB: int64(i + 1), Name: fmt.Sprintf("Actor %d", i+1), Role: fmt.Sprintf("Role %d", i+1)}
	}
	titles := make([]core.Title, total)
	for i := range titles {
		id := int64(i + 1)
		titles[i] = core.Title{
			Key: core.MovieKey(id), Type: core.TypeMovie, IDs: core.IDs{TMDB: id},
			Title: fmt.Sprintf("Import movie %04d", id), Released: time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC),
			Cast: cast, Genres: []string{"Drama", "Comedy"},
		}
	}
	readID := func(key core.RatingKey) int64 {
		t.Helper()
		var id int64
		err := db.QueryRowContext(ctx, `SELECT id FROM frontend_compact_ids
 WHERE surface='xtream' AND kind='item' AND ref=?`, key.String()).Scan(&id)
		if err != nil {
			t.Fatalf("read Xtream ID for %v: %v", key, err)
		}
		return id
	}
	var seed []core.Title
	for i := range writers {
		seed = append(seed, titles[i*stride])
	}
	if err := c.UpsertDetailedTitles(ctx, seed); err != nil {
		t.Fatal(err)
	}
	existing := make(map[core.RatingKey]int64, len(seed))
	for _, title := range seed {
		existing[title.Key] = readID(title.Key)
	}

	start := make(chan struct{})
	errs := make([]error, writers)
	var wg sync.WaitGroup
	for i := range writers {
		wg.Go(func() {
			<-start
			first := i * stride
			errs[i] = c.UpsertDetailedTitles(ctx, titles[first:first+rangeSize])
		})
	}
	close(start)
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Errorf("importer %d returned %v", i, err)
		}
	}

	var stored, mapped, unique, valid int
	err = db.QueryRowContext(ctx, `SELECT count(*),count(i.id),count(DISTINCT i.id),
 count(*) FILTER (WHERE i.id BETWEEN 1 AND 2147483647)
 FROM catalog_titles t LEFT JOIN frontend_compact_ids i
 ON i.surface='xtream' AND i.kind='item' AND i.ref=t.key::text
 WHERE t.type='movie' AND t.key BETWEEN ? AND ?`,
		int64(titles[0].Key), int64(titles[total-1].Key)).Scan(&stored, &mapped, &unique, &valid)
	if err != nil {
		t.Fatal(err)
	}
	if stored != total || mapped != total || unique != total || valid != total {
		t.Errorf("stored=%d mapped=%d distinct IDs=%d valid IDs=%d, want %d each", stored, mapped, unique, valid, total)
	}
	for key, before := range existing {
		if after := readID(key); after != before {
			t.Errorf("title %v changed Xtream ID from %d to %d", key, before, after)
		}
	}
}
