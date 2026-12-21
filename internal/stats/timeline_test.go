package stats

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/events"
	"github.com/braedonsaunders/ether/internal/logredact"
	"github.com/braedonsaunders/ether/internal/perftrace"
	"github.com/braedonsaunders/ether/internal/playback"
	"github.com/braedonsaunders/ether/internal/store"
)

func TestPlaybackFailurePublisherOwnsTimelineRekey(t *testing.T) {
	for _, protocol := range []core.Protocol{"emby", "jellyfin"} {
		t.Run(string(protocol), func(t *testing.T) {
			ctx := t.Context()
			db := store.OpenTest(t)
			now := time.Date(2026, 12, 20, 20, 0, 0, 0, time.UTC)
			svc := New(db, Options{Now: func() time.Time { return now }})
			t.Cleanup(func() { _ = svc.Close(context.Background()) })
			sink := NewSessionLogSink()
			svc.AttachLogSink(sink)

			started := now.Add(-time.Second)
			caps := core.ClientCaps{Protocol: protocol, ClientID: "player"}
			play := &core.PlaySession{
				ID: "failed-source", UserID: 7, Key: core.MovieKey(42), ClientID: caps.ClientID, Client: caps,
				StartedAt: started,
				Experience: &core.PlayExperience{
					Requested: true, RequestedAt: started, StartTime: -1, StartFailure: core.ErrNotAvailable.Error(),
				},
			}
			if err := svc.Record(ctx, play, true, core.ErrNotAvailable.Error()); err != nil {
				t.Fatal(err)
			}

			bus := events.NewBus(events.BusOptions{Now: func() time.Time { return now }})
			defer bus.Close()
			sub := bus.Subscribe(events.SubscriptionOptions{Patterns: []string{events.EventPlaybackSessionFailed}})
			origin := "http " + string(protocol)
			requestCtx, cancelRequest := context.WithCancel(perftrace.WithOrigin(ctx, origin))
			defer cancelRequest()
			requestCtx, requestStats := store.WithQueryStats(requestCtx)
			bus.PublishPlaybackAttemptFailure(requestCtx, "plan", &core.User{ID: play.UserID}, play.Key, nil, caps,
				core.ErrNotAvailable, core.ErrNotAvailable.Error(), started)
			cancelRequest()
			var ev events.Envelope
			select {
			case ev = <-sub.C():
			default:
				t.Fatal("playback attempt failure was not delivered")
			}
			if got := perftrace.Origin(ev.CarryPlaybackQueryStats(ctx)); got != origin {
				t.Fatalf("published origin = %q, want %q", got, origin)
			}

			// The refusal has a queued entry of its own when Activity learns
			// that the failure belongs to the already recorded session.
			alias := refusalRowPrefix + cmp.Or(ev.Meta.PlaybackAttemptID, ev.ID)
			logCtx, logStats := store.WithQueryStats(ctx)
			logger := slog.New(sink.Wrap(slog.NewTextHandler(io.Discard, nil)))
			logger.InfoContext(logCtx, "Source failed", "session", alias)

			observerCtx, observerStats := store.WithQueryStats(ctx)
			svc.ObservePlaybackFailure(observerCtx, ev)
			if err := svc.FlushTimeline(ctx); err != nil {
				t.Fatal(err)
			}

			count := func(stats *store.QueryStats, prefix string) int64 {
				var n int64
				for _, stmt := range stats.Statements() {
					if strings.HasPrefix(stmt.SQL, prefix) && strings.Contains(stmt.SQL, "stats_play_timeline") {
						n += stmt.Count
					}
				}
				return n
			}
			if reads, inserts := count(requestStats, "SELECT at_ms"), count(requestStats, "INSERT"); reads != 1 || inserts != 1 {
				t.Errorf("publisher rekey reads = %d, inserts = %d, want 1 each", reads, inserts)
			}
			if inserts := count(logStats, "INSERT"); inserts != 1 {
				t.Errorf("original log inserts = %d, want 1", inserts)
			}
			if reads := count(observerStats, "SELECT at_ms"); reads != 0 {
				t.Errorf("observer rekey reads = %d, want 0", reads)
			}
			var playID string
			if err := db.QueryRowContext(ctx, `SELECT play_id FROM stats_play_timeline WHERE message=?`, "Source failed").Scan(&playID); err != nil || playID != play.ID {
				t.Fatalf("rekeyed timeline play = %q, err = %v, want %q", playID, err, play.ID)
			}
		})
	}
}

func TestTimelineKeepsCallerAccountingThroughCoalescing(t *testing.T) {
	ctx := t.Context()
	db, err := store.OpenMemory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	now := time.Date(2026, 11, 18, 1, 0, 0, 0, time.UTC)
	svc := New(db, Options{Now: func() time.Time { return now }})
	defer svc.Close(ctx)

	sink := NewSessionLogSink()
	svc.AttachLogSink(sink)
	logger := slog.New(sink.Wrap(slog.NewTextHandler(io.Discard, nil)))
	first := core.PlaySession{ID: "first", UserID: 9, ClientID: "shield", Key: 3003, StartedAt: now.Add(-2 * time.Second), BytesServed: 2 << 20}
	if err := svc.Record(ctx, &first, true, ""); err != nil {
		t.Fatal(err)
	}
	second := first
	second.ID, second.StartedAt = "second", now

	eventCtx, cancelEvent := context.WithCancel(ctx)
	eventCtx, eventStats := store.WithQueryStats(eventCtx)
	cancelEvent()
	svc.ObserveTimeline(playback.TimelineEvent{
		Context: eventCtx, SessionID: second.ID, Kind: "quality", Message: "Switched quality",
	})
	debugCtx, cancelDebug := context.WithCancel(ctx)
	debugCtx, debugStats := store.WithQueryStats(debugCtx)
	logger.With("session", second.ID).DebugContext(debugCtx, "Opened replacement source")
	cancelDebug()

	// A failing destination promotes the replacement's buffered debug record
	// during aliasing. Its insert still belongs to the original logger.
	warnCtx, warnStats := store.WithQueryStats(ctx)
	logger.WarnContext(warnCtx, "Source stalled", "session", first.ID)
	aliasCtx, cancelAlias := context.WithCancel(ctx)
	aliasCtx, aliasStats := store.WithQueryStats(aliasCtx)
	err = svc.Record(aliasCtx, &second, true, "")
	cancelAlias()
	if err != nil {
		t.Fatal(err)
	}

	flushCtx, flushStats := store.WithQueryStats(ctx)
	if err := svc.FlushTimeline(flushCtx); err != nil {
		t.Fatal(err)
	}
	count := func(stats *store.QueryStats, prefix string) int64 {
		var n int64
		for _, stmt := range stats.Statements() {
			if strings.HasPrefix(stmt.SQL, prefix) && strings.Contains(stmt.SQL, "stats_play_timeline") {
				n += stmt.Count
			}
		}
		return n
	}
	for _, caller := range []struct {
		name  string
		stats *store.QueryStats
	}{
		{"event", eventStats}, {"buffered debug", debugStats}, {"warning", warnStats}, {"alias", aliasStats},
	} {
		if n := count(caller.stats, "INSERT INTO"); n != 1 {
			t.Errorf("%s: timeline inserts = %d, want 1", caller.name, n)
		}
	}
	if n := count(eventStats, "SELECT CAST(COALESCE(MAX(seq)"); n != 1 {
		t.Errorf("event: timeline sequence reads = %d, want 1", n)
	}
	if reads, deletes := count(aliasStats, "SELECT at_ms"), count(aliasStats, "DELETE FROM"); reads != 1 || deletes != 1 {
		t.Errorf("alias: timeline rekey reads = %d, deletes = %d, want 1 each", reads, deletes)
	}
	if n := flushStats.Queries(); n != 0 {
		t.Errorf("flush: queries = %d, want 0", n)
	}
	var canonical, orphaned int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM stats_play_timeline WHERE play_id=?`, first.ID).Scan(&canonical); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM stats_play_timeline WHERE play_id=?`, second.ID).Scan(&orphaned); err != nil {
		t.Fatal(err)
	}
	if canonical != 3 || orphaned != 0 {
		t.Fatalf("timeline rows after coalescing = %d canonical, %d orphaned, want 3 and 0", canonical, orphaned)
	}
}

func TestPlayTimelineCaptureCapRetentionAndEmptyState(t *testing.T) {
	ctx := context.Background()
	db, err := store.OpenMemory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	now := time.Date(2026, 11, 18, 1, 0, 0, 0, time.UTC)
	svc := New(db, Options{Now: func() time.Time { return now }})
	defer svc.Close(ctx)

	sink := NewSessionLogSink()
	sink.SetResolver(func(id string) string {
		if id == "enc-public-1" {
			return "sess-fail-1"
		}
		return id
	})
	svc.AttachLogSink(sink)

	var out bytes.Buffer
	level := new(slog.LevelVar)
	level.Set(slog.LevelDebug)
	base := slog.NewTextHandler(&out, &slog.HandlerOptions{Level: level})
	logger := slog.New(logredact.Handler(sink.Wrap(base)))

	// 1. Healthy session: Info+ captured, Debug suppressed, unrelated logs ignored.
	healthy := &core.PlaySession{
		ID:          "sess-ok",
		UserID:      7,
		ClientID:    "apple-tv",
		Key:         1001,
		Username:    "Sam",
		TitleName:   "Arrival (2016)",
		Client:      core.ClientCaps{ClientID: "apple-tv", DeviceName: "Living Room TV", Platform: "tvOS"},
		Decision:    core.DecisionDirectPlay,
		StartedAt:   now,
		BytesServed: 8 << 20,
	}
	if err := svc.Record(ctx, healthy, false, ""); err != nil {
		t.Fatal(err)
	}
	svc.ObserveTimeline(playback.TimelineEvent{
		SessionID: "sess-ok",
		At:        now,
		Kind:      "started",
		Level:     "info",
		Message:   "Playback requested",
		Detail:    "Living Room TV · tvOS",
	})
	logger.Debug("routine chunk read", "session", "sess-ok", "offset", 0)
	logger.Info("playback delivery decision", "session", "sess-ok", "decision", "directplay")
	logger.Info("unrelated background task", "job", "cleanup")
	now = now.Add(5 * time.Second)
	if err := svc.Record(ctx, healthy, true, ""); err != nil {
		t.Fatal(err)
	}
	if err := svc.FlushTimeline(ctx); err != nil {
		t.Fatal(err)
	}

	tl, err := svc.PlayTimeline(ctx, "sess-ok")
	if err != nil {
		t.Fatal(err)
	}
	if tl.Failed || tl.Error != "" || len(tl.Entries) != 2 {
		t.Fatalf("healthy timeline = %+v, want 2 entries (event + info log, no debug)", tl)
	}
	if tl.Entries[0].Type != "event" || tl.Entries[1].Type != "log" || !strings.Contains(tl.Entries[1].Detail, "decision=directplay") {
		t.Fatalf("unexpected healthy entries: %+v", tl.Entries)
	}

	// 2. Failing session with encoder ID mapping, secret redaction, and buffered Debug promotion.
	now = now.Add(10 * time.Minute)
	failStart := now
	svc.ObserveTimeline(playback.TimelineEvent{
		SessionID: "sess-fail-1",
		At:        failStart,
		Kind:      "started",
		Level:     "info",
		Message:   "Playback requested",
	})
	sessLog := logger.With("session", "sess-fail-1")
	now = now.Add(200 * time.Millisecond)
	sessLog.Debug("probing candidate header", "release", "rel-a", "apikey", "topsecret-key")
	now = now.Add(400 * time.Millisecond)
	// Encoder log attributed to public encoder ID resolves to sess-fail-1 and triggers failing Debug capture.
	logger.Warn("source read failed", "session", "enc-public-1", "url", "https://news.example/get?X-Plex-Token=secret-plex-tok")
	now = now.Add(300 * time.Millisecond)
	sessLog.Debug("retrying backup provider", "provider", "spare")
	failedPlay := &core.PlaySession{
		ID:          "sess-fail-1",
		UserID:      7,
		ClientID:    "apple-tv",
		Key:         2002,
		Username:    "Sam",
		TitleName:   "Blade Runner 2049 (2017)",
		Client:      core.ClientCaps{ClientID: "apple-tv", DeviceName: "Living Room TV", Platform: "tvOS"},
		StartedAt:   failStart,
		BytesServed: 0,
		Experience: &core.PlayExperience{
			Requested:    true,
			RequestedAt:  failStart,
			StartTime:    -1,
			StartFailure: "every release failed (2 tried): open Blade.Runner.2049: missing article",
		},
	}
	if err := svc.Record(ctx, failedPlay, true, "every release failed (2 tried): open Blade.Runner.2049: missing article (apikey=rawsecret)"); err != nil {
		t.Fatal(err)
	}
	if err := svc.FlushTimeline(ctx); err != nil {
		t.Fatal(err)
	}

	// Zero-byte failed plays must resolve via PlayByID AND HTTP /plays/{id}/timeline.
	detail, err := svc.PlayByID(ctx, "sess-fail-1")
	if err != nil {
		t.Fatalf("PlayByID zero-byte failed play: %v", err)
	}
	gotFailed, _ := detail["failed"].(bool)
	gotErr, _ := detail["error"].(string)
	if !gotFailed || strings.Contains(gotErr, "rawsecret") || !strings.Contains(gotErr, "every release failed (2 tried)") {
		t.Fatalf("PlayByID detail = %+v", detail)
	}

	mux := svc.ActivityHandler()
	req := httptest.NewRequest(http.MethodGet, "/plays/sess-fail-1/timeline", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /plays/sess-fail-1/timeline = %d %s", rec.Code, rec.Body.String())
	}
	var failTL PlayTimeline
	if err := json.Unmarshal(rec.Body.Bytes(), &failTL); err != nil {
		t.Fatal(err)
	}
	if !failTL.Failed || !strings.Contains(failTL.Error, "every release failed (2 tried)") || strings.Contains(rec.Body.String(), "secret") {
		t.Fatalf("failed timeline payload leaked secret or missed error: %s", rec.Body.String())
	}
	var sawBufferedDebug, sawAfterDebug, sawWarn bool
	for _, e := range failTL.Entries {
		if e.Level == "debug" && strings.Contains(e.Message, "probing candidate header") {
			sawBufferedDebug = true
		}
		if e.Level == "debug" && strings.Contains(e.Message, "retrying backup provider") {
			sawAfterDebug = true
		}
		if e.Level == "warn" && strings.Contains(e.Message, "source read failed") {
			sawWarn = true
		}
	}
	if !sawBufferedDebug || !sawWarn || !sawAfterDebug {
		t.Fatalf("expected buffered debug, warn, and post-failure debug entries; got %+v", failTL.Entries)
	}

	// 3. Coalesced viewing sessions re-key timeline rows onto the canonical stats_plays row.
	now = now.Add(10 * time.Minute)
	part1 := &core.PlaySession{ID: "coalesce-1", UserID: 9, ClientID: "shield", Key: 3003, Username: "Alex", TitleName: "Heat (1995)", StartedAt: now, BytesServed: 2 << 20}
	svc.ObserveTimeline(playback.TimelineEvent{SessionID: "coalesce-1", At: now, Kind: "started", Level: "info", Message: "Initial open"})
	if err := svc.Record(ctx, part1, true, ""); err != nil {
		t.Fatal(err)
	}
	now = now.Add(2 * time.Second)
	part2 := &core.PlaySession{ID: "coalesce-2", UserID: 9, ClientID: "shield", Key: 3003, Username: "Alex", TitleName: "Heat (1995)", StartedAt: now, BytesServed: 4 << 20}
	svc.ObserveTimeline(playback.TimelineEvent{SessionID: "coalesce-2", At: now, Kind: "quality", Level: "info", Message: "Reopened after quality change"})
	if err := svc.Record(ctx, part2, true, ""); err != nil {
		t.Fatal(err)
	}
	if err := svc.FlushTimeline(ctx); err != nil {
		t.Fatal(err)
	}
	coalescedTL, err := svc.PlayTimeline(ctx, "coalesce-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(coalescedTL.Entries) != 2 || coalescedTL.Entries[1].Message != "Reopened after quality change" {
		t.Fatalf("coalesced timeline = %+v", coalescedTL.Entries)
	}

	// 4. Cap at TimelineCap (300): keep opening 60 + newest 240.
	now = now.Add(10 * time.Minute)
	cappedPlay := &core.PlaySession{ID: "sess-cap", UserID: 7, ClientID: "web", Key: 4004, Username: "Sam", TitleName: "Dune (2021)", StartedAt: now, BytesServed: 8 << 20}
	if err := svc.Record(ctx, cappedPlay, true, ""); err != nil {
		t.Fatal(err)
	}
	for i := range 360 {
		svc.ObserveTimeline(playback.TimelineEvent{
			SessionID: "sess-cap",
			At:        now.Add(time.Duration(i) * 100 * time.Millisecond),
			Kind:      "candidate",
			Level:     "info",
			Message:   fmt.Sprintf("step-%03d", i),
		})
	}
	if err := svc.FlushTimeline(ctx); err != nil {
		t.Fatal(err)
	}
	capTL, err := svc.PlayTimeline(ctx, "sess-cap")
	if err != nil {
		t.Fatal(err)
	}
	if !capTL.Capped || len(capTL.Entries) != TimelineCap {
		t.Fatalf("capped timeline len=%d capped=%v, want %d and true", len(capTL.Entries), capTL.Capped, TimelineCap)
	}
	if capTL.Entries[0].Message != "step-000" || capTL.Entries[timelineKeepHead-1].Message != fmt.Sprintf("step-%03d", timelineKeepHead-1) {
		t.Fatalf("head not preserved: first=%q 60th=%q", capTL.Entries[0].Message, capTL.Entries[timelineKeepHead-1].Message)
	}
	if capTL.Entries[len(capTL.Entries)-1].Message != "step-359" {
		t.Fatalf("tail not preserved: last=%q", capTL.Entries[len(capTL.Entries)-1].Message)
	}

	// 5. Pre-existing play without timeline rows returns empty entries (200 OK), unknown play returns 404.
	if _, err := db.ExecContext(ctx, `INSERT INTO stats_plays(id,user_id,rating_key,username,title,platform,device,decision,started,updated,ended,bytes,duration_ms,failovers,error,node_id,measured,played) VALUES('legacy-play',7,5005,'Sam','Alien (1979)','tvOS','Apple TV','directplay',1700000000,1700001000,1700001000,10485760,1000000,0,'','solo',0,1)`); err != nil {
		t.Fatal(err)
	}
	legacyRec := httptest.NewRecorder()
	mux.ServeHTTP(legacyRec, httptest.NewRequest(http.MethodGet, "/plays/legacy-play/timeline", nil))
	if legacyRec.Code != http.StatusOK {
		t.Fatalf("legacy play timeline status = %d", legacyRec.Code)
	}
	var legacyTL PlayTimeline
	if err := json.Unmarshal(legacyRec.Body.Bytes(), &legacyTL); err != nil {
		t.Fatal(err)
	}
	if len(legacyTL.Entries) != 0 || legacyTL.Failed {
		t.Fatalf("legacy play timeline = %+v, want empty entries", legacyTL)
	}
	missingRec := httptest.NewRecorder()
	mux.ServeHTTP(missingRec, httptest.NewRequest(http.MethodGet, "/plays/does-not-exist/timeline", nil))
	if missingRec.Code != http.StatusNotFound {
		t.Fatalf("missing play timeline status = %d, want 404", missingRec.Code)
	}

	// 6. Retention: Prune keeps timelines whose stats_plays row exists (even months later) and drops old orphans.
	svc.ObserveTimeline(playback.TimelineEvent{SessionID: "orphan-session", At: now, Kind: "started", Level: "info", Message: "Unclaimed prepare"})
	if err := svc.FlushTimeline(ctx); err != nil {
		t.Fatal(err)
	}
	now = now.Add(180 * 24 * time.Hour)
	if _, err := svc.Prune(ctx); err != nil {
		t.Fatal(err)
	}
	afterPrune, err := svc.PlayTimeline(ctx, "sess-cap")
	if err != nil || len(afterPrune.Entries) != TimelineCap {
		t.Fatalf("Prune dropped retained play timeline: len=%d err=%v", len(afterPrune.Entries), err)
	}
	var orphanCount int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM stats_play_timeline WHERE play_id='orphan-session'`).Scan(&orphanCount); err != nil {
		t.Fatal(err)
	}
	if orphanCount != 0 {
		t.Fatalf("orphan timeline rows remaining after Prune = %d, want 0", orphanCount)
	}
}

func TestPlayTimelineHandlesConcurrentPeerSeqAdvance(t *testing.T) {
	ctx := context.Background()
	db, err := store.OpenMemory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn}))
	now := time.Date(2026, 12, 14, 20, 0, 0, 0, time.UTC)
	svc := New(db, Options{Now: func() time.Time { return now }, Logger: logger})
	defer svc.Close(ctx)

	play := &core.PlaySession{
		ID:          "sess-cluster-1",
		UserID:      7,
		ClientID:    "web",
		Key:         1001,
		Username:    "Sam",
		TitleName:   "Dune (2021)",
		Client:      core.ClientCaps{ClientID: "web", DeviceName: "Browser", Platform: "Web"},
		Decision:    core.DecisionTranscode,
		StartedAt:   now,
		BytesServed: 8 << 20,
	}
	if err := svc.Record(ctx, play, false, ""); err != nil {
		t.Fatal(err)
	}
	svc.ObserveTimeline(playback.TimelineEvent{
		SessionID: play.ID,
		At:        now,
		Kind:      "started",
		Level:     "info",
		Message:   "Playback requested",
	})
	if err := svc.FlushTimeline(ctx); err != nil {
		t.Fatal(err)
	}

	// Simulate a peer cluster node inserting rows for the same play_id in the
	// shared database while this node holds a cached seqByPlay[play.ID] == 1.
	for _, seq := range []int64{2, 3} {
		if _, err := db.ExecContext(ctx,
			`INSERT INTO stats_play_timeline(play_id,seq,at_ms,entry_type,kind,level,message,detail) VALUES(?,?,?,?,?,?,?,?)`,
			play.ID, seq, now.Add(time.Duration(seq)*time.Second).UnixMilli(), "log", "", "info", fmt.Sprintf("peer-entry-%d", seq), "",
		); err != nil {
			t.Fatal(err)
		}
	}

	svc.ObserveTimeline(playback.TimelineEvent{
		SessionID: play.ID,
		At:        now.Add(4 * time.Second),
		Kind:      "fallback",
		Level:     "info",
		Message:   "Switched to local transcode",
	})
	svc.ObserveTimeline(playback.TimelineEvent{
		SessionID: play.ID,
		At:        now.Add(5 * time.Second),
		Kind:      "playing",
		Level:     "info",
		Message:   "Local playback active",
	})
	if err := svc.FlushTimeline(ctx); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(logs.String(), "playback timeline batch unfinished") {
		t.Fatalf("unexpected timeline batch warning after peer seq advance: %s", logs.String())
	}

	tl, err := svc.PlayTimeline(ctx, play.ID)
	if err != nil {
		t.Fatal(err)
	}
	if tl == nil || len(tl.Entries) != 5 {
		t.Fatalf("timeline entries = %+v, want 5 entries", tl)
	}
	if tl.Entries[3].Seq != 4 || tl.Entries[3].Message != "Switched to local transcode" || tl.Entries[4].Seq != 5 || tl.Entries[4].Message != "Local playback active" {
		t.Fatalf("local entries after peer advance = %+v", tl.Entries[3:])
	}
}
