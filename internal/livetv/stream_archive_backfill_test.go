package livetv

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/braedonsaunders/ether/internal/store"
)

// An input merged from another channel carries that channel's archive. A
// lineup stored before inputs carried their own gets them from the backfill
// after the server listens, and a reader derives them until it has.
func TestStreamArchiveBackfillGivesMergedInputsTheirDonorsArchive(t *testing.T) {
	ctx := context.Background()
	s := testService(t, Options{})
	donor := Channel{ID: "d", Kind: "iptv", SourceID: "src", StreamURL: "http://example.test/live/1.ts", Archive: &ChannelArchive{Days: 3, Mode: "xtream"}}
	receiver := Channel{ID: "r", Kind: "iptv", StreamSources: []StreamSource{{ID: "in1", URL: donor.StreamURL, MergedFrom: "d", Enabled: true}}}
	for _, ch := range []Channel{donor, receiver} {
		b, err := json.Marshal(ch)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.o.DB.ExecContext(ctx, `INSERT INTO livetv_channels(id,data) VALUES(?,?)`, ch.ID, b); err != nil {
			t.Fatal(err)
		}
	}
	if receiver.ArchiveDays() != 0 {
		t.Fatal("the stored receiver already has an archive")
	}

	derived, err := deriveStoredArchives(ctx, s.o.DB, []Channel{receiver})
	if err != nil {
		t.Fatal(err)
	}
	if derived[0] == nil || derived[0].ArchiveDays() != 3 || derived[0].StreamSources[0].archive.ChannelID != "d" {
		t.Fatalf("a reader derives %+v for the merged input", derived[0])
	}

	chunk := streamArchiveChunk(store.SQLite)
	cursor, finished := "", false
	for turns := 0; !finished; turns++ {
		if turns > 3 {
			t.Fatal("the backfill does not finish")
		}
		tx, err := s.o.DB.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		if cursor, finished, err = chunk(ctx, tx, cursor); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	var raw []byte
	if err := s.o.DB.QueryRowContext(ctx, `SELECT data FROM livetv_channels WHERE id='r'`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var stored Channel
	if err := json.Unmarshal(raw, &stored); err != nil {
		t.Fatal(err)
	}
	if stored.ArchiveDays() != 3 || stored.StreamSources[0].archive == nil || stored.StreamSources[0].archive.ChannelID != "d" {
		t.Fatalf("the backfill stored %s", raw)
	}
	if err := s.o.DB.QueryRowContext(ctx, `SELECT data FROM livetv_channels WHERE id='d'`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &stored); err != nil {
		t.Fatal(err)
	}
	if stored.ArchiveDays() != 3 || len(stored.StreamSources) != 1 || stored.StreamSources[0].archive == nil {
		t.Fatalf("the legacy donor was stored as %s", raw)
	}
}
