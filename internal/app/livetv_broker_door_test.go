package app

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/livetv"
)

// Lose the coordinator's renewal while leaving its worker and input running.
// A second server must restore a broker path, including its original grant.
func TestLiveBrokerChangesDoor(t *testing.T) {
	pair := newServerPair(t)
	ctx := t.Context()
	a, b := pair.apps[0], pair.apps[1]
	for _, server := range pair.apps {
		defer server.startLiveTVPlacement(ctx)()
	}
	until(t, "live placement", func() bool { return a.liveTVWorkAllowed() && b.liveTVWorkAllowed() && a.playStore().Enabled() })
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".ts") {
			fmt.Fprint(w, "same piece")
			return
		}
		w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
		fmt.Fprint(w, "#EXTM3U\n#EXT-X-TARGETDURATION:4\n#EXTINF:4,\n/a.ts\n#EXTINF:4,\n/b.ts\n")
	}))
	defer up.Close()
	ch, err := a.livetv.SaveChannel(ctx, livetv.Channel{ID: "broker", Name: "Broker", Number: "2", Kind: "iptv", Enabled: true, StreamURL: up.URL + "/index.m3u8"})
	if err != nil {
		t.Fatal(err)
	}
	b.livetv.LineupWritten(ctx)
	viewer, err := a.users.Owner(ctx)
	if err != nil {
		t.Fatal(err)
	}
	device := core.Device{ID: "screen"}
	req := frontend.PlanRequest{Protocol: "jellyfin", Channel: ch.ID, Viewer: viewer, Device: device, Caps: core.ClientCaps{ClientID: frontend.PlaybackClientID("jellyfin", device.ID)}}
	plan, err := a.frontends.broker.Plan(ctx, req)
	if err != nil {
		t.Fatal("plan", err)
	}
	pub, err := a.frontends.broker.Open(ctx, frontend.OpenRequest{Protocol: req.Protocol, Viewer: viewer, PlanID: plan.ID, Device: device})
	if err != nil {
		t.Fatal("open", err)
	}
	get := func(server *App, path string, want int) {
		t.Helper()
		w := httptest.NewRecorder()
		r := httptest.NewRequestWithContext(ctx, http.MethodGet, path, nil)
		// Disable ordinary forwarding back to the old broker.
		r.Header.Set(core.DeliveryHopHeader, "1")
		server.frontends.broker.ServeMediaFor(req.Protocol, w, r)
		if w.Code != want || want == 200 && !strings.Contains(w.Body.String(), "#EXTINF:") {
			t.Fatalf("broker got %d want %d: %.140s", w.Code, want, w.Body.String())
		}
	}
	get(a, pub.MediaPath, 200)
	a.playStore().Close()
	start := time.Now()
	get(b, strings.Replace(pub.MediaPath, "/live/", "-changed/live/", 1), 404)
	get(b, pub.MediaPath, 200)
	t.Logf("same broker grant and live worker recovered in %v", time.Since(start))
	rec, err := b.playStore().Lookup(ctx, "live", pub.ID)
	if err != nil || !b.playStore().Owns(rec) || rec.Epoch != 2 {
		t.Fatalf("broker did not take over the session: %v, epoch %d", err, rec.Epoch)
	}
	if len(a.livetv.ViewingSessions()) != 1 || len(b.livetv.ViewingSessions()) != 0 {
		t.Fatal("worker was replaced")
	}
	if err := b.frontends.broker.Stop(ctx, frontend.SessionAccess{Protocol: req.Protocol, Device: device, Viewer: viewer}, pub.ID); err != nil {
		t.Fatal(err)
	}
	get(b, pub.MediaPath, 404)
}
