package resolver

import (
	"context"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

// A list card never reads a release set on its own path: a set this
// process does not hold is reported missing and read behind, several
// titles per statement, and the stored order comes back intact.
func TestReleaseSetPublishedReadsMissingSetsBehind(t *testing.T) {
	db := store.OpenTest(t)
	stored, empty := core.MovieKey(41), core.MovieKey(42)
	for i, id := range []string{"b", "a"} {
		if _, err := db.ExecContext(context.Background(), `INSERT INTO resolver_release_set(rating_key,member,batch,seq,release_json) VALUES(?,?,?,?,?)`,
			int64(stored), id, 1, i, `{"ID":"`+id+`"}`); err != nil {
			t.Fatal(err)
		}
	}
	svc := New(&fakeIndexer{}, fakeHealth{}, db, testCfg(), Options{})
	defer svc.Close()
	for _, key := range []core.RatingKey{stored, empty} {
		if svc.ReleaseSetPublished(&core.Title{Key: key}) {
			t.Fatalf("set %v reported published before it was read", key)
		}
	}
	for _, key := range []core.RatingKey{stored, empty} {
		for !svc.ReleaseSetPublished(&core.Title{Key: key}) {
			time.Sleep(time.Millisecond)
		}
	}
	members, _, known := svc.releaseSetFor(context.Background(), stored)
	if !known || len(members) != 2 || members[0].rel.ID != "b" || members[1].rel.ID != "a" {
		t.Fatalf("stored set = %+v known=%v, want b then a", members, known)
	}
	if _, _, known := svc.releaseSetFor(context.Background(), empty); known {
		t.Fatal("a title with nothing stored must stay unknown")
	}
}
