package artwork

import (
	"context"
	"testing"
	"time"
)

// Keeping an image a request served never waits on the SQLite writer: the
// vault loop writes the promotion. Behind a long catalogue write chunk that
// wait held every Plex poster, and its pool connection, for seconds.
func TestKeptUseDoesNotWaitOnTheWriter(t *testing.T) {
	db := artworkTestDB(t)
	im := NewImages(ImagesOptions{Database: db, Node: "test", PackDir: t.TempDir()})
	defer im.Close()
	<-im.vault.initialized
	const key = "poster/kept-later"
	if err := im.vault.put(context.Background(), artworkKey(key), []byte("poster bytes"), "image/jpeg", false, time.Now(), false); err != nil {
		t.Fatal(err)
	}

	// Hold the writer the way a catalogue chunk does.
	tx, err := db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`UPDATE artwork_entries SET used=used WHERE node=?`, "test"); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		im.recordVaultUse(WithKeptArtwork(context.Background()), key)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		_ = tx.Rollback()
		t.Fatal("a kept use waited on the writer")
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}

	im.Close() // the vault loop writes queued promotions before it exits
	var kept bool
	if err := db.QueryRow(`SELECT kept FROM artwork_entries WHERE node=? AND key=?`, "test", artworkKey(key)).Scan(&kept); err != nil {
		t.Fatal(err)
	}
	if !kept {
		t.Fatal("the queued promotion was not written")
	}
}
