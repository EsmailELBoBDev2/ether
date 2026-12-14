package pluginitems

import (
	"testing"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

func TestPostgresReleaseSecondMemberTracksItemMetadata(t *testing.T) {
	ctx := t.Context()
	s, db := openTestService(t, Options{})
	if store.DialectOf(db) != store.Postgres {
		t.Skip("PostgreSQL trigger test")
	}
	const pluginID, libraryID = "test.release-metadata", 86
	decl := sampleBookDecl()
	if _, err := s.UpsertKind(ctx, pluginID, libraryID, decl, false); err != nil {
		t.Fatal(err)
	}
	item := core.KindItem{ID: "a", Level: "series", Title: "Book", Year: 2024, Released: 1704067200}
	if _, err := s.UpsertItems(ctx, pluginID, decl.Key, []core.KindItem{item}); err != nil {
		t.Fatal(err)
	}
	ref := core.NewItemRef(pluginID, decl.Key, item.ID)
	const year, addedAt = 2025, 1735689600
	if _, err := db.ExecContext(ctx, "UPDATE plugin_items SET year=?,added_at=? WHERE item_ref=?", year, addedAt, ref); err != nil {
		t.Fatal(err)
	}
	var gotYear int
	var gotAddedAt int64
	if err := db.QueryRowContext(ctx, `SELECT year,added_at FROM plugin_facet_number_member
WHERE item_ref=? AND kind='release-second' AND bucket=?`, ref, item.Released).Scan(&gotYear, &gotAddedAt); err != nil {
		t.Fatal(err)
	}
	if gotYear != year || gotAddedAt != addedAt {
		t.Fatalf("release-second metadata = (%d, %d), want (%d, %d)", gotYear, gotAddedAt, year, addedAt)
	}
}

func TestSQLiteUnchangedItemSkipsFacetAndCollectionWrites(t *testing.T) {
	ctx := t.Context()
	s, db := openTestService(t, Options{})
	if store.DialectOf(db) != store.SQLite {
		t.Skip("SQLite trigger test")
	}
	const pluginID, libraryID, collectionID = "test.unchanged-facets", 86, 7
	decl := sampleBookDecl()
	if _, err := s.UpsertKind(ctx, pluginID, libraryID, decl, false); err != nil {
		t.Fatal(err)
	}
	item := core.KindItem{ID: "a", Level: "series", Title: "Book", Year: 2024, Rating: 5.25, Released: 1704067200}
	if _, err := s.UpsertItems(ctx, pluginID, decl.Key, []core.KindItem{item}); err != nil {
		t.Fatal(err)
	}
	ref := core.NewItemRef(pluginID, decl.Key, item.ID)
	playlist := core.NewItemRef(pluginID, decl.Key, "playlist")
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()

	if err := s.ReplaceCollectionItemsTx(ctx, tx, collectionID, []core.ItemRef{ref}); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO plugin_item_members(item_ref,position,member_ref) VALUES(?,0,?)", playlist, ref); err != nil {
		t.Fatal(err)
	}
	if err := syncPlaylistOrderTx(ctx, tx, playlist, 1); err != nil {
		t.Fatal(err)
	}

	var before, after int64
	if err := tx.QueryRowContext(ctx, "SELECT total_changes()").Scan(&before); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE plugin_items SET year=year,rating=rating,released=released,sort_title=sort_title
WHERE item_ref=?`, ref); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRowContext(ctx, "SELECT total_changes()").Scan(&after); err != nil {
		t.Fatal(err)
	}
	if delta := after - before; delta != 1 {
		t.Fatalf("unchanged update affected %d rows, want only the source item", delta)
	}

	if _, err := tx.ExecContext(ctx, "UPDATE plugin_items SET year=2025,rating=7,released=1735689600 WHERE item_ref=?", ref); err != nil {
		t.Fatal(err)
	}
	var collectionYear, playlistYear, yearCount, dateCount, ratingCount int
	if err := tx.QueryRowContext(ctx, `
SELECT (SELECT year FROM plugin_collection_items WHERE collection_id=? AND item_ref=?),
       (SELECT year FROM plugin_playlist_order WHERE playlist_ref=? AND position=0),
       (SELECT cnt FROM plugin_facet_number_count
        WHERE library_id=? AND level='series' AND kind='year' AND field='' AND bucket=2025),
       (SELECT cnt FROM plugin_facet_number_count
        WHERE library_id=? AND level='series' AND kind='released' AND field='' AND bucket=2025),
       (SELECT cnt FROM plugin_facet_number_count
        WHERE library_id=? AND level='series' AND kind='rating' AND field='' AND bucket=?)`,
		collectionID, ref, playlist, libraryID, libraryID, libraryID, facetFloatKey(7)).
		Scan(&collectionYear, &playlistYear, &yearCount, &dateCount, &ratingCount); err != nil {
		t.Fatal(err)
	}
	if collectionYear != 2025 || playlistYear != 2025 || yearCount != 1 || dateCount != 1 || ratingCount != 1 {
		t.Fatalf("combined change did not propagate: collection year=%d playlist year=%d counts year=%d date=%d rating=%d",
			collectionYear, playlistYear, yearCount, dateCount, ratingCount)
	}
}
