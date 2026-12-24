package sessions

import (
	"maps"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

// The numbers that versions up to 0.4.1 gave out go when nobody can still know
// them, a slot's earlier than a release's. A week before, a listing shows the new
// number, and the old one plays on until its row goes. An old number never names
// another version.
func TestOldPartNumbersGoAfterTheirTime(t *testing.T) {
	ctx := t.Context()
	db := store.OpenTest(t)
	clock := time.Unix(1_800_000_000, 0)
	r := NewVariantIDs(db, func() time.Time { return clock })
	episode, movie := core.EpisodeKey(95396, 1, 1), core.MovieKey(603)
	slot := core.VersionSlotSelector{Kind: "alternative", Ordinal: 1}.ID()
	refs := map[string]VariantRef{
		"slot": {Key: episode, ReleaseID: slot}, "used slot": {Key: movie, ReleaseID: slot}, "release": {Key: movie, ReleaseID: "rel"},
	}
	// The sessions test store does not register the catalogue migrations.
	if _, err := db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS catalog_plex_part_anchors (id BIGINT PRIMARY KEY, rating_key BIGINT NOT NULL UNIQUE)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO catalog_plex_part_anchors(id,rating_key) VALUES(71,?),(72,?)`, int64(episode), int64(movie)); err != nil {
		t.Fatal(err)
	}
	old := map[string]int64{}
	for name, ref := range refs {
		old[name] = VariantHash(ref.Key, ref.ReleaseID)
		if _, err := db.ExecContext(ctx, `INSERT INTO variants_ids(media_id,rating_key,release_id,last_seen) VALUES(?,?,?,?)`, old[name], int64(ref.Key), ref.ReleaseID, clock.Unix()); err != nil {
			t.Fatal(err)
		}
	}
	start := clock
	day := 24 * time.Hour
	for _, step := range []struct {
		after         time.Duration
		listed, plays map[string]bool // with the old number
	}{
		{6 * day, map[string]bool{"slot": true, "used slot": true, "release": true}, map[string]bool{"slot": true, "used slot": true, "release": true}},
		{8 * day, map[string]bool{"release": true}, map[string]bool{"slot": true, "used slot": true, "release": true}},
		{15 * day, map[string]bool{"used slot": true, "release": true}, map[string]bool{"used slot": true, "release": true}},
		{30 * day, map[string]bool{"release": true}, map[string]bool{"release": true}},
		{84 * day, map[string]bool{}, map[string]bool{"release": true}},
		{91 * day, map[string]bool{}, map[string]bool{}},
	} {
		clock = start.Add(step.after)
		// Somebody plays with one of them on the last day.
		live := []int64{}
		if step.after == 15*day {
			live = append(live, old["used slot"])
		}
		if _, err := r.Prune(ctx, live, nil); err != nil {
			t.Fatal(err)
		}
		all := make([]VariantRef, 0, len(refs))
		for _, ref := range refs {
			all = append(all, ref)
		}
		ids, err := r.ReadIDs(ctx, all)
		if err != nil {
			t.Fatal(err)
		}
		listed, plays := map[string]bool{}, map[string]bool{}
		for name, ref := range refs {
			if ids[ref] == old[name] {
				listed[name] = true
			} else if name != "release" && !core.IsConfiguredVersionPartID(ids[ref]) {
				t.Errorf("after %v the %s has no new number: %d", step.after, name, ids[ref])
			}
			if got, ok := r.Lookup(old[name]); ok && got == ref {
				plays[name] = true
			} else if ok {
				t.Errorf("after %v the old number of the %s names %v", step.after, name, got)
			}
		}
		if !maps.Equal(listed, step.listed) || !maps.Equal(plays, step.plays) {
			t.Errorf("after %v: listed %v, plays %v; want %v, %v", step.after, listed, plays, step.listed, step.plays)
		}
	}
}
