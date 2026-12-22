package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/events"
	"github.com/braedonsaunders/ether/internal/notify"
	"github.com/braedonsaunders/ether/internal/store"
)

// A barrier, not a slow handler: synchronous trace settlement prevents HTTP
// completion. The gate's asynchronous mode must deliver the response while
// still joining and charging all retained work before reading the trace.
func TestPerfObserverSettlementTransport(t *testing.T) {
	for _, async := range []bool{false, true} {
		name := "synchronous"
		if async {
			name = "gate-async"
		}
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "trace.jsonl")
			t.Setenv(PerfTraceEnv, path)
			db, err := store.OpenPath(t.Context(), filepath.Join(t.TempDir(), "work.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			p := newPerfObserver(slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)))
			defer store.CaptureCallSites(false)
			entered, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			finish := func() { once.Do(func() { close(release) }) }
			defer p.close()
			defer finish()
			p.asyncTrace = async
			p.settleTrace = func(ctx context.Context) {
				close(entered)
				<-release
				var one int
				if err := db.QueryRowContext(ctx, "SELECT 1").Scan(&one); err != nil {
					t.Error(err)
				}
			}
			srv := httptest.NewServer(p.wrap("plex", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "ok") })))
			defer srv.Close()
			// Unblock settlement before server.Close even on a failed assertion.
			defer finish()
			client := srv.Client()
			client.Timeout = 250 * time.Millisecond
			defer client.CloseIdleConnections()
			done := make(chan error, 1)
			var body []byte
			var status int
			go func() {
				req, _ := http.NewRequest(http.MethodGet, srv.URL, nil)
				req.Header.Set(PerfTagHeader, "transport")
				resp, err := client.Do(req)
				if err == nil {
					body, err = io.ReadAll(resp.Body)
					status = resp.StatusCode
					resp.Body.Close()
				}
				done <- err
			}()
			select {
			case <-entered:
			case <-time.After(3 * time.Second):
				t.Fatal("settle hook never entered")
			}
			clientErr := <-done
			err = clientErr
			if async && err != nil {
				t.Fatalf("settlement delayed response: %v", err)
			}
			if !async && !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("want client deadline behind synchronous barrier, got %v", err)
			}
			if async && (status != 200 || string(body) != "ok") {
				t.Fatalf("response changed: %d %q", status, body)
			}
			finish()
			// server.Close joins the synchronous handler; waitTraces joins async work.
			srv.Close()
			p.close()
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var rec PerfTraceRecord
			if err = json.Unmarshal(data, &rec); err != nil {
				t.Fatal(err)
			}
			if rec.Queries != 1 || rec.Rows != 1 || rec.Status != 200 {
				t.Fatalf("retained work lost: %+v", rec)
			}
			t.Logf("async=%v client_error=%v trace_queries=%d rows=%d", async, clientErr, rec.Queries, rec.Rows)
		})
	}
}

func TestRouteSweepJoinsPlaybackFailureNotificationEnqueues(t *testing.T) {
	if target, ok := store.NewTestPostgresTarget(t); ok {
		t.Setenv(config.DatabaseURLEnv, target)
	}
	a := setupTestAppIn(t, t.TempDir(), true, Options{fixtureSweepNotifications: true}, nil)
	if a.perf.sweepNotificationEnqueues == nil {
		t.Fatal("sweep fixture missed the failure notification bridge")
	}
	if err := a.waitForIdle(t.Context()); err != nil {
		t.Fatal(err)
	}
	blocked, release := make(chan struct{}), make(chan struct{})
	finish := sync.OnceFunc(func() { close(release) })
	holdFirst := sync.OnceFunc(func() {
		close(blocked)
		<-release
	})
	defer a.notifications.Subscribe(func(ev notify.Event) {
		if ev.Kind == "playback.error" {
			holdFirst()
		}
	})()
	defer finish()

	traces := make(chan PerfTraceRecord, 1)
	probe := make(chan bool, 1)
	a.perf.mu.Lock()
	a.perf.asyncTrace = true
	a.perf.sweepCollect = true
	a.perf.sweepTrace = func(rec PerfTraceRecord) { traces <- rec }
	a.perf.sweepSettle = func(ctx context.Context) bool {
		// With one callback held and another queued, even a short settlement
		// must hit its deadline. The real sweep wait then records both reads.
		check, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
		probe <- a.settleRouteSweepApp(check)
		cancel()
		return a.settleRouteSweepApp(ctx)
	}
	a.perf.mu.Unlock()
	srv := httptest.NewServer(a.perf.wrap("emby", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for range 2 {
			if err := a.eventBus.PublishTyped(events.EventPlaybackSessionFailed,
				events.PlaybackSessionFailedPayload{Error: "fixture playback failure"}, events.WithPlaybackQueryStats(r.Context())); err != nil {
				t.Error(err)
			}
		}
		_, _ = io.WriteString(w, "ok")
	})))
	defer srv.Close()
	defer finish()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+"/emby/Items/fixture/PlaybackInfo", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set(PerfTagHeader, "sweep-cold|notify")
	response, err := srv.Client().Do(req)
	if err != nil {
		t.Fatalf("HTTP response waited for notification settlement: %v", err)
	}
	body, err := io.ReadAll(response.Body)
	response.Body.Close()
	if err != nil || response.StatusCode != http.StatusOK || string(body) != "ok" {
		t.Fatalf("response status %d, body %q, error %v", response.StatusCode, body, err)
	}
	select {
	case <-blocked:
	case <-ctx.Done():
		t.Fatal("notification observer did not enter")
	}
	select {
	case settled := <-probe:
		if settled {
			t.Fatal("sweep settled with the observer held and a second event queued")
		}
	case <-ctx.Done():
		t.Fatal("sweep did not observe the bounded wait")
	}
	finish()
	select {
	case rec := <-traces:
		var count, open int64
		for _, stmt := range rec.Statements {
			if stmt.SQL == "SELECT config FROM notify_channels ORDER BY id" {
				count += stmt.Count
				open += stmt.Open
			}
		}
		if rec.Unsettled || rec.Status != http.StatusOK || count != 2 || open != 0 {
			t.Fatalf("trace status=%d unsettled=%t notification queries=%d open=%d", rec.Status, rec.Unsettled, count, open)
		}
	case <-ctx.Done():
		t.Fatal("sweep trace did not finish after observer release")
	}
}
