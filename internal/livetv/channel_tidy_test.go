package livetv

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/ramcache"
	"github.com/braedonsaunders/ether/internal/store"
)

func tidyCall(t *testing.T, s *Service, action string, req tidyRequest, status int) tidyResult {
	t.Helper()
	raw, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	var result tidyResult
	if code := ownerJSON(t, s, "POST", "/tidy/"+action, string(raw), &result); code != status {
		t.Fatalf("%s: got %d want %d", action, code, status)
	}
	return result
}
func applyGroupRule(t *testing.T, s *Service, req tidyRequest) tidyResult {
	t.Helper()
	req.Revision = tidyCall(t, s, "preview", req, 200).Revision
	return tidyCall(t, s, "apply", req, 200)
}

func TestTidyGroupRefreshAndRestore(t *testing.T) {
	var refreshed atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/logos" {
			fmt.Fprint(w, `[{"name":"Harbor Sports","url":"https://img.invalid/harbor.png"}]`)
			return
		}
		names := []string{"US| Harbor Sports FHD VIP", "US| Summit 2 FHD VIP"}
		if refreshed.Load() {
			names = []string{"US| Juniper Kids FHD VIP", "US| Delta Nine FHD VIP", "US| North County News FHD VIP"}
		}
		fmt.Fprintln(w, "#EXTM3U")
		for i, n := range names {
			fmt.Fprintf(w, "#EXTINF:-1 tvg-id=\"c%d\" group-title=\"East\",%s\nhttps://streams.invalid/%d.m3u8\n", i, n, i)
		}
	}))
	defer srv.Close()
	ctx := t.Context()
	s := testService(t, Options{DB: store.OpenTest(t), HTTPClient: srv.Client(), LogoHTTP: srv.Client(), LogoIndexURL: func() string { return srv.URL + "/logos" }})
	for _, id := range []string{"a", "b"} {
		if _, err := s.ImportSource(ctx, Source{ID: id, Name: id, PlaylistURL: srv.URL + "/" + id + ".m3u"}); err != nil {
			t.Fatal(err)
		}
	}
	get := func(source, id string) Channel {
		t.Helper()
		cs, err := s.Channels(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range cs {
			if c.SourceID == source && c.ProviderGuideID == id {
				return c
			}
		}
		t.Fatalf("missing %s/%s", source, id)
		return Channel{}
	}
	req := tidyRequest{Action: "clean", Groups: []tidyGroup{{SourceID: "a", Group: "East"}}, Limit: 1}
	preview := tidyCall(t, s, "preview", req, 200)
	if preview.Total != 2 || len(preview.Rows) != 1 || get("a", "c0").Tidy != nil {
		t.Fatal(preview)
	}
	req.Revision = preview.Revision
	if got := tidyCall(t, s, "apply", req, 200); got.Changed != 2 {
		t.Fatal(got)
	}
	tidyCall(t, s, "apply", req, 409)
	req.Revision = ""
	first := get("a", "c0")
	if first.Name != "Harbor Sports" || first.Logo != "https://img.invalid/harbor.png" || !automaticName(first.Tidy) || first.ProviderName != get("b", "c0").Name {
		t.Fatalf("first %+v", first)
	}
	second := get("a", "c1")
	second.Name = "Family"
	if _, err := s.SaveChannel(ctx, second); err != nil {
		t.Fatal(err)
	}
	refreshed.Store(true)
	if _, err := s.RefreshSource(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	if got := get("a", "c0"); got.Name != "Juniper Kids" || got.ID != first.ID || got.Logo != "" || got.Number != first.Number {
		t.Fatalf("rename %+v", got)
	}
	if got := get("a", "c1"); got.Name != "Family" || got.ProviderName != "US| Delta Nine FHD VIP" {
		t.Fatalf("manual %+v", got)
	}
	if got := get("a", "c2"); got.Name != "North County News" {
		t.Fatalf("new %+v", got)
	}
	applyGroupRule(t, s, tidyRequest{Action: "clean", Restore: true, ChannelIDs: []string{first.ID}})
	if _, err := s.RefreshSource(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	if got := get("a", "c0"); got.Name != "US| Juniper Kids FHD VIP" || !tidyFlags(got).KeepOriginal {
		t.Fatalf("exception %+v", got)
	}
	req.Restore = true
	applyGroupRule(t, s, req)
	if get("a", "c1").Name != "Family" || get("a", "c2").Name != "US| North County News FHD VIP" {
		t.Fatal("restore failed")
	}
}

func TestTidyWriterYieldsAndFencesOwnerEdits(t *testing.T) {
	ctx := t.Context()
	s := testService(t, Options{DB: store.OpenTest(t)})
	var playlist strings.Builder
	playlist.WriteString("#EXTM3U\n")
	for n := 1; n <= 95; n++ {
		fmt.Fprintf(&playlist, "#EXTINF:-1 tvg-id=\"local%d\",UK| Willow %d HD\nhttps://example.invalid/%d\n", n, n, n)
	}
	if _, err := s.ImportSource(ctx, Source{ID: "local", Name: "Local", Playlist: playlist.String()}); err != nil {
		t.Fatal(err)
	}
	list, err := s.Channels(ctx)
	if err != nil || len(list) != 95 {
		t.Fatal(err, len(list))
	}
	last := list[len(list)-1]
	turns := 0
	hooked := context.WithValue(ctx, tidyWriterTiming{}, func(held bool) {
		if held {
			return
		}
		turns++
		if turns == 1 {
			last.Name = "My channel"
			if _, err := s.SaveChannel(ctx, last); err != nil {
				t.Fatal(err)
			}
		}
	})
	req := tidyRequest{Action: "clean", All: true}
	req.Revision = tidyCall(t, s, "preview", req, 200).Revision
	result, err := s.tidyChannels(hooked, req, true)
	if !errors.Is(err, ErrChannelChanged) || result.Changed != 32 || turns != 2 {
		t.Fatalf("fence %+v turns %d err %v", result, turns, err)
	}
	req.Revision = ""
	applyGroupRule(t, s, req)
	req.Restore = true
	applyGroupRule(t, s, req)
	got, err := s.Channel(ctx, last.ID)
	if err != nil || got.Name != "My channel" {
		t.Fatal(got.Name, err)
	}
	for _, c := range list[:len(list)-1] {
		restored, err := s.Channel(ctx, c.ID)
		if err != nil || restored.Name != c.Name || restored.Tidy != nil {
			t.Fatal(c.ID, restored.Name, err)
		}
	}
}
func TestTidyUndoReadsFreshValues(t *testing.T) {
	ctx := t.Context()
	s := testService(t, Options{})
	source := Source{ID: "local", Name: "Local", Playlist: m3uFixture("a=US| Hills HD")}
	if _, err := s.ImportSource(ctx, source); err != nil {
		t.Fatal(err)
	}
	applyGroupRule(t, s, tidyRequest{Action: "clean", All: true})
	req := tidyRequest{Action: "clean", All: true, Restore: true}
	page := tidyCall(t, s, "preview", req, 200)
	if len(page.Rows) != 1 || page.Rows[0].Name != "Hills" || page.Rows[0].NextName != "US| Hills HD" {
		t.Fatal("stale presentation", page)
	}
	source.Playlist = m3uFixture("a=US| Hills HD", "b=US| Valley HD")
	if _, err := s.ImportSource(ctx, source); err != nil {
		t.Fatal(err)
	}
	req.Revision = page.Revision
	tidyCall(t, s, "apply", req, 409)
	req.Revision = ""
	if got := applyGroupRule(t, s, req); got.Changed != 2 {
		t.Fatalf("old membership after import %+v", got)
	}
}

func TestTidyPagedGroupCollision(t *testing.T) {
	ctx := t.Context()
	s := testService(t, Options{})
	var playlist strings.Builder
	playlist.WriteString("#EXTM3U\n")
	for i := range 2052 {
		name := fmt.Sprintf("UK| Willow %d HD", i)
		if i == 0 {
			name = "UK| Valley UHD"
		}
		if i == 2050 || i == 2051 {
			name = "UK| Valley HD"
		}
		fmt.Fprintf(&playlist, "#EXTINF:-1 tvg-id=\"ch%d\" group-title=\"G%d\",%s\nhttps://owner.invalid/%d\n", i, i%2, name, i)
	}
	if _, err := s.ImportSource(ctx, Source{ID: "many", Name: "Many", Playlist: playlist.String()}); err != nil {
		t.Fatal(err)
	}
	applyGroupRule(t, s, tidyRequest{Action: "clean", All: true})
	cs, err := s.Channels(ctx)
	if err != nil || len(cs) != 2052 {
		t.Fatal(err, len(cs))
	}
	want := map[string]string{"ch0": "UK| Valley UHD", "ch2050": "UK| Valley HD", "ch2051": "Valley"}
	for _, c := range cs {
		if value, ok := want[c.GuideID]; ok {
			if c.Name != value {
				t.Fatalf("%s = %q, want %q", c.GuideID, c.Name, value)
			}
			delete(want, c.GuideID)
		}
	}
	if len(want) != 0 {
		t.Fatal(want)
	}
}

func TestTidyUndoPageSelection(t *testing.T) {
	seen := 0
	for page := range tidyUndoPositions(200000, 128, func(i int) bool { return i%3 == 0 }) {
		if cap(page) != 128 || len(page) == 0 {
			t.Fatalf("page len=%d cap=%d", len(page), cap(page))
		}
		for _, pos := range page {
			if pos != 3*seen {
				t.Fatalf("position %d, want %d", pos, 3*seen)
			}
			seen++
		}
	}
	if seen != 66667 {
		t.Fatalf("selected %d", seen)
	}
}

func TestTidyUndoPagesRespectEdits(t *testing.T) {
	ctx := t.Context()
	s := testService(t, Options{})
	var playlist strings.Builder
	playlist.WriteString("#EXTM3U\n")
	for n := range 310 {
		fmt.Fprintf(&playlist, "#EXTINF:-1 tvg-id=\"id%d\" group-title=\"Bay\",UK| Lake %d HD\nhttps://example.invalid/%d\n", n, n, n)
	}
	if _, err := s.ImportSource(ctx, Source{ID: "local", Name: "Local", Playlist: playlist.String()}); err != nil {
		t.Fatal(err)
	}
	r := tidyRequest{Action: "clean", Groups: []tidyGroup{{SourceID: "local", Group: "Bay"}}}
	cs, err := s.Channels(ctx)
	if err != nil || len(cs) != 310 {
		t.Fatal(err, len(cs))
	}
	r.Exclude = []string{cs[128].ID}
	applyGroupRule(t, s, r)
	r.Restore, r.Exclude = true, nil
	r.Revision = tidyCall(t, s, "preview", r, 200).Revision
	turns := 0
	last := cs[309]
	q := context.WithValue(ctx, tidyWriterTiming{}, func(held bool) {
		if held {
			return
		}
		turns++
		if turns == 4 {
			last.Name = "Owner edit"
			if _, err := s.SaveChannel(ctx, last); err != nil {
				t.Fatal(err)
			}
		}
	})
	got, err := s.tidyChannels(q, r, true)
	if !errors.Is(err, ErrChannelChanged) || got.Changed != 128 {
		t.Fatalf("restore fence %+v %v", got, err)
	}
	r.Revision = ""
	applyGroupRule(t, s, r)
	for i, c := range cs {
		after, err := s.Channel(ctx, c.ID)
		if i == 309 {
			c.Name = last.Name
		}
		if err != nil || after.Name != c.Name || (i == 128) != tidyFlags(after).KeepOriginal {
			t.Fatalf("row %d name=%q exception=%v err=%v", i, after.Name, tidyFlags(after).KeepOriginal, err)
		}
	}
}
func TestTidyLogoRequests(t *testing.T) {
	var calls atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		fmt.Fprint(w, `[{"name":"Hills","url":"https://image.invalid/hills"}]`)
	}))
	defer srv.Close()
	ctx := t.Context()
	cache := ramcache.New()
	defer cache.Close()
	cache.SetBudget(8 << 20)
	s := testService(t, Options{ReviewCache: cache, LogoHTTP: srv.Client(), LogoIndexURL: func() string { return srv.URL }})
	if _, err := s.ImportSource(ctx, Source{ID: "local", Name: "Local", Playlist: m3uFixture("a=US| Hills HD", "b=US| Bay HD")}); err != nil {
		t.Fatal(err)
	}
	calls.Store(0)
	req := tidyRequest{Action: "clean", All: true, Limit: 1}
	req.Revision = tidyCall(t, s, "preview", req, 200).Revision
	req.Offset++
	tidyCall(t, s, "preview", req, 200)
	tidyCall(t, s, "apply", req, 200)
	if calls.Load() != 1 {
		t.Fatalf("index fetched %d times in one review", calls.Load())
	}
}

func TestTidyOffKeepsExistingQueries(t *testing.T) {
	ctx := t.Context()
	s := testService(t, Options{})
	if _, err := s.ImportSource(ctx, Source{ID: "coast", Name: "Coast", Playlist: m3uFixture("a=US| Hills HD")}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.channelSummaries(ctx); err != nil {
		t.Fatal(err)
	}
	q, stats := store.WithQueryStats(ctx)
	// Before cleanup: snapshot generation + channels, one schedule read,
	// one enabled check and one warm lineup generation check.
	pre, err := readImportSnapshot(q, s.o.DB, "coast")
	if err != nil || pre.cleanup != "" {
		t.Fatal(pre, err)
	}
	if _, err = s.loadScheduledSources(q); err != nil {
		t.Fatal(err)
	}
	if !s.enabled(q) {
		t.Fatal("missing channels")
	}
	rows, err := s.channelSummaries(q)
	if err != nil || len(rows) != 1 || rows[0].Name != "US| Hills HD" || rows[0].Tidy != nil {
		t.Fatal(rows, err)
	}
	if stats.Queries() != 5 || stats.Writes() != 0 {
		t.Fatal(stats.Queries(), stats.Writes(), stats.Statements())
	}
	assertTidyEmpty(t, s)
}

func assertTidyEmpty(t *testing.T, s *Service) {
	t.Helper()
	var n int
	err := s.o.DB.QueryRowContext(t.Context(), `SELECT (SELECT count(*) FROM livetv_cleanup_job)+(SELECT count(*) FROM livetv_cleanup_rows)+(SELECT count(*) FROM livetv_cleanup_rules)`).Scan(&n)
	if err != nil || n != 0 {
		t.Fatalf("cleanup rows=%d err=%v", n, err)
	}
}

func TestTidyPeerTakeover(t *testing.T) {
	ctx := t.Context()
	s := testService(t, Options{})
	if _, err := s.ImportSource(ctx, Source{ID: "coast", Name: "Coast", Playlist: m3uFixture("a=US| Hills HD")}); err != nil {
		t.Fatal(err)
	}
	peer := testService(t, Options{DB: s.o.DB})
	if err := peer.resumeTidy(ctx); err != nil {
		t.Fatal(err)
	}
	rows, err := s.channelSummaries(ctx)
	if err != nil || len(rows) != 1 {
		t.Fatal(rows, err)
	}
	gen, err := tidyGeneration(ctx, s.o.DB)
	if err != nil {
		t.Fatal(err)
	}
	req := tidyRequest{Action: "clean", All: true}
	job := tidyIntent{Request: req, Reviewed: []tidyGroup{{SourceID: "coast", Group: rows[0].Group}}, Generation: gen}
	if err = s.prepareTidy(ctx, "original", job, rows, func(int) bool { return true }); err != nil {
		t.Fatal(err)
	}
	if err = peer.resumeTidy(ctx); !errors.Is(err, ErrChannelChanged) {
		t.Fatal("live lease stolen", err)
	}
	if _, err = s.o.DB.ExecContext(ctx, "UPDATE livetv_cleanup_job SET until_ms=0"); err != nil {
		t.Fatal(err)
	}
	if _, err = peer.loadScheduledSources(ctx); err != nil {
		t.Fatal(err)
	}
	// Observe the commit, not the wake channel the active peer consumes.
	deadline := time.After(time.Minute)
	for {
		pending, err := readTidyPolicy(ctx, s.o.DB)
		if err != nil {
			t.Fatal(err)
		}
		if !pending.Busy {
			break
		}
		select {
		case <-deadline:
			t.Fatal("peer did not reclaim expired job")
		case <-time.After(100 * time.Millisecond):
		}
	}
	c, err := s.Channel(ctx, rows[0].ID)
	if err != nil || c.Name != "Hills" {
		t.Fatal(c.Name, err)
	}
	tx, err := s.beginOwnerGroupWrite(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	err = s.renewTidy(ctx, tx, "original")
	tx.Rollback()
	if !errors.Is(err, ErrChannelChanged) {
		t.Fatal("old holder could write", err)
	}
	req.Restore = true
	applyGroupRule(t, peer, req)
	assertTidyEmpty(t, s)
}

func TestTidyStaleEditorAfterUndo(t *testing.T) {
	ctx := t.Context()
	s := testService(t, Options{})
	if _, err := s.ImportSource(ctx, Source{ID: "coast", Name: "Coast", Playlist: m3uFixture("a=US| Hills HD")}); err != nil {
		t.Fatal(err)
	}
	req := tidyRequest{Action: "clean", All: true}
	applyGroupRule(t, s, req)
	rows, err := s.Channels(ctx)
	if err != nil || len(rows) != 1 {
		t.Fatal(rows, err)
	}
	id := rows[0].ID
	var legacy Channel
	var raw []byte
	if err = s.o.DB.QueryRowContext(ctx, "SELECT data FROM livetv_channels WHERE id=?", id).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(raw, &legacy); err != nil || legacy.Name != "US| Hills HD" || legacy.ProviderName != "" {
		t.Fatal("downgrade spelling", legacy.Name, legacy.ProviderName, err)
	}
	req.Restore = true
	applyGroupRule(t, s, req)
	var saved Channel
	if code := ownerJSON(t, s, "PATCH", "/channels/"+id, `{"favorite":true}`, &saved); code != 200 || !saved.Favorite || saved.Name != "US| Hills HD" {
		t.Fatal(code, saved.Name, saved.Favorite)
	}
	assertTidyEmpty(t, s)
}

// Stop the background lane after one real page. A foreground writer must
// commit before cleanup can start its next page, on apply and on restore.
func TestTidyForegroundTurn(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	s := testService(t, Options{DB: db})
	var playlist strings.Builder
	playlist.WriteString("#EXTM3U\n")
	for i := range 96 {
		fmt.Fprintf(&playlist, "#EXTINF:-1 tvg-id=\"a%d\",UK| Willow %d HD\nhttps://owner.invalid/live/%d.m3u8\n", i, i, i)
	}
	if _, err = s.ImportSource(ctx, Source{ID: "shore", Name: "Shore", Playlist: playlist.String()}); err != nil {
		t.Fatal(err)
	}
	if _, err = db.ExecContext(ctx, "CREATE TABLE foreground_history(id INTEGER PRIMARY KEY)"); err != nil {
		t.Fatal(err)
	}
	for idx, restore := range []bool{false, true} {
		req := tidyRequest{Action: "clean", All: true, Restore: restore}
		req.Revision = tidyCall(t, s, "preview", req, 200).Revision
		before := store.BackgroundHoldWaits(ctx, db)
		var release func()
		blocked := make(chan struct{})
		q := context.WithValue(ctx, tidyWriterTiming{}, func(held bool) {
			if held || release != nil {
				return
			}
			release = store.HoldBackgroundWriters(ctx, db)
			close(blocked)
		})
		done := make(chan error, 1)
		go func() { _, err := s.tidyChannels(q, req, true); done <- err }()
		select {
		case <-blocked:
		case err := <-done:
			t.Fatalf("no page committed: %v", err)
		}
		deadline := time.Now().Add(time.Minute)
		for store.BackgroundHoldWaits(ctx, db) == before && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
		waited := store.BackgroundHoldWaits(ctx, db) > before
		start := time.Now()
		_, writeErr := db.ExecContext(ctx, "INSERT INTO foreground_history(id) VALUES(?)", idx)
		elapsed := time.Since(start)
		release()
		if err := <-done; err != nil || writeErr != nil || !waited {
			t.Fatalf("restore=%v waited=%v cleanup=%v foreground=%v", restore, waited, err, writeErr)
		}
		t.Logf("restore=%v foreground write during hold %s", restore, elapsed)
	}
}
