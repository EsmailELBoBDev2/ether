package newznab

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

func TestSearchCacheDoesNotWaitForSQLiteWriter(t *testing.T) {
	ctx := t.Context()
	db, err := store.OpenPath(ctx, filepath.Join(t.TempDir(), "ether.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	c := New(testConfig("https://x"), db, Options{})
	defer c.cacheWriter.close()

	results := make([]core.Release, 400)
	for i := range results {
		results[i] = core.Release{
			ID: fmt.Sprint(i), Name: strings.Repeat("A returned release. ", 40),
			NZBURL: "https://x/api?id=" + fmt.Sprint(i),
		}
	}
	c.cachePut(ctx, "old", results)
	waitSearchCache(t, c.cacheWriter)
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()

	done := make(chan error, 1)
	go func() {
		c.cachePut(ctx, "new", results)
		got, ok := c.cacheGet(ctx, "old")
		if !ok || len(got) != len(results) {
			done <- fmt.Errorf("cache read during write: hit=%v, count=%d", ok, len(got))
			return
		}
		done <- nil
	}()
	select {
	case err = <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("search cache admission or read waited for the writer")
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	waitSearchCache(t, c.cacheWriter)
	var raw string
	if err := db.QueryRowContext(ctx, "SELECT results FROM newznab_cache WHERE cache_key='new'").Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if len(raw) > searchCacheRowLimit || !strings.HasPrefix(raw, store.CompressedJSONPrefix) {
		t.Fatalf("stored search has %d bytes", len(raw))
	}
	if got, ok := c.decodeCached(raw); !ok || len(got) != len(results) || got[399].NZBURL != results[399].NZBURL {
		t.Fatal("packed search lost a playable result")
	}
}
