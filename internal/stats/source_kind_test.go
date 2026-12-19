package stats

import (
	"context"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

func TestPlaySourceKind(t *testing.T) {
	for name, tc := range map[string]struct {
		p    *core.PlaySession
		want string
	}{
		"nil":          {nil, ""},
		"no release":   {&core.PlaySession{Origin: "Local file"}, ""},
		"usenet nzb":   {&core.PlaySession{Resolution: &core.Resolution{Release: core.Release{NZBURL: "https://indexer.example/get/1"}}}, sourceKindUsenet},
		"usenet guid":  {&core.PlaySession{Resolution: &core.Resolution{Release: core.Release{GUID: "nzb:inst:abc"}}}, sourceKindUsenet},
		"torznab":      {&core.PlaySession{Resolution: &core.Resolution{Release: core.Release{Protocol: core.ProtocolTorrent}}}, sourceKindTorrent},
		"stremio btih": {&core.PlaySession{Resolution: &core.Resolution{Release: core.Release{Protocol: core.ProtocolHTTP, GUID: "btih:0123456789abcdef0123456789abcdef01234567"}}}, sourceKindTorrent},
		"add-on http":  {&core.PlaySession{Resolution: &core.Resolution{Release: core.Release{Protocol: core.ProtocolHTTP}}}, ""},
		"no transport": {&core.PlaySession{Resolution: &core.Resolution{Release: core.Release{Name: "Show.S01E01"}}}, ""},
	} {
		if got := playSourceKind(tc.p); got != tc.want {
			t.Errorf("%s: got %q, want %q", name, got, tc.want)
		}
	}
}

func TestHistoryReportsUsenetOrTorrentSource(t *testing.T) {
	ctx := context.Background()
	db, err := store.OpenMemory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	svc := New(db, Options{Now: func() time.Time { return now }})
	play := func(id string, key core.RatingKey, start time.Time, release core.Release, origin string) {
		t.Helper()
		p := core.PlaySession{
			ID: id, UserID: 7, Username: "Sam", Key: key, TitleName: "Harbor Lights",
			StartedAt: start, Decision: core.DecisionDirectPlay, BytesServed: 10 << 20, Origin: origin,
			Resolution: &core.Resolution{Release: release},
			Info:       core.MediaInfo{Duration: 60 * time.Minute},
			Experience: &core.PlayExperience{Requested: true, RequestedAt: start, Pictured: true, PicturedAt: start.Add(time.Second), StartTime: time.Second},
		}
		if err := svc.Record(ctx, &p, true, ""); err != nil {
			t.Fatal(err)
		}
	}
	play("nzb", 901, now.Add(-3*time.Hour), core.Release{ID: "r1", Name: "Harbor.Lights.1080p", NZBURL: "https://indexer.example/get/1"}, "Usenet")
	// TorBox serves the torrent, so origin names the service, not the protocol.
	play("tor", 902, now.Add(-2*time.Hour), core.Release{ID: "r2", Name: "Harbor.Lights.2160p", Protocol: core.ProtocolTorrent, InfoHash: "0123456789abcdef0123456789abcdef01234567"}, "TorBox")
	play("local", 903, now.Add(-time.Hour), core.Release{ID: "r3", Name: "Harbor.Lights.mkv"}, "Local file")

	rows, err := svc.History(ctx, now.Add(-24*time.Hour), now, 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, r := range rows {
		got[r.ID] = r.SourceKind
	}
	want := map[string]string{"nzb": sourceKindUsenet, "tor": sourceKindTorrent, "local": ""}
	for id, kind := range want {
		if k, ok := got[id]; !ok || k != kind {
			t.Errorf("%s: source kind %q (present %v), want %q; rows %v", id, k, ok, kind, got)
		}
	}

	// A later record without a release keeps the stored kind.
	p := core.PlaySession{ID: "tor", UserID: 7, Username: "Sam", Key: 902, TitleName: "Harbor Lights", StartedAt: now.Add(-2 * time.Hour), Decision: core.DecisionDirectPlay}
	if err := svc.Record(ctx, &p, true, ""); err != nil {
		t.Fatal(err)
	}
	var kind string
	if err := db.QueryRow(`SELECT source_kind FROM stats_plays WHERE id='tor'`).Scan(&kind); err != nil || kind != sourceKindTorrent {
		t.Fatalf("source kind after a record without a release: %q %v", kind, err)
	}
}
