package plex

import (
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/frontend"
)

// A Plex app left on its pause screen keeps reporting "paused". Once the
// paused-stream limit passes, its next timeline must end the player.
func TestPausedTimelineEndsPlayerAfterPauseLimit(t *testing.T) {
	var clock atomic.Int64
	clock.Store(time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC).Unix())
	f := newFixture(func(d *testServerDeps) {
		d.Deps.Host.Now = func() time.Time { return time.Unix(clock.Load(), 0) }
	})
	defer f.srv.Close()
	cfg := f.srv.cfg()
	cfg.Server.PausedStreamMinutes = 20
	f.srv.mutateHost(func(h *frontend.Host) {
		h.HostConfig = func() frontend.HostConfig { return cfg }
	})

	timeline := func(state string) string {
		t.Helper()
		rec := f.request(t, http.MethodGet, "/:/timeline?ratingKey=1000000000000550&state="+state+"&time=5000&duration=100000",
			map[string]string{"X-Plex-Session-Identifier": "px", "X-Plex-Token": friendToken})
		if rec.Code != http.StatusOK {
			t.Fatalf("timeline %s: %d", state, rec.Code)
		}
		return rec.Body.String()
	}
	listed := func() bool {
		for _, e := range f.srv.sessions.list() {
			if e.client.SessionID == "px" {
				return true
			}
		}
		return false
	}

	timeline("playing")
	timeline("paused")
	clock.Add(19 * 60)
	if body := timeline("paused"); strings.Contains(body, "terminationCode") {
		t.Fatalf("ended before the limit: %s", body)
	}
	// Resuming starts the count again.
	timeline("playing")
	timeline("paused")
	clock.Add(19 * 60)
	if body := timeline("paused"); strings.Contains(body, "terminationCode") {
		t.Fatalf("pause clock not reset by playing: %s", body)
	}
	if !listed() {
		t.Fatal("paused stream not listed before the limit")
	}
	clock.Add(2 * 60)
	body := timeline("paused")
	if !strings.Contains(body, `terminationCode="2006"`) || !strings.Contains(body, "paused for more than 20 minutes") {
		t.Fatalf("no termination after the limit: %s", body)
	}
	if listed() {
		t.Fatal("stream still listed after the pause limit")
	}
	// The stop is delivered once; a player that starts again is not blocked.
	if body := timeline("playing"); strings.Contains(body, "terminationCode") {
		t.Fatalf("termination repeated on a new start: %s", body)
	}
}
