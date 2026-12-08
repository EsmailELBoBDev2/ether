package sessions

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/frontend/kit/caps"
)

func TestRequestQueryCredential(t *testing.T) {
	refused := []string{
		"https://ether.example/Videos/1/stream?Static=true&api_key=standing-secret",
		"https://ether.example/Videos/1/stream?ApiKey=standing-secret",
		"https://ether.example/Videos/1/stream?X-Emby-Token=standing-secret",
		"https://ether.example/Videos/1/stream?X-MediaBrowser-Token=standing-secret",
		"https://ether.example/Videos/1/stream?X-Emby-Authorization=MediaBrowser%20Token%3Dsecret",
		"https://ether.example/Videos/1/stream?X-Plex-Token=standing-secret",
		"https://ether.example/Videos/1/stream?Authorization=Bearer+secret",
		"https://ether.example/Videos/1/stream?token=standing-secret",
		"https://ether.example/Videos/1/stream?access_token=standing-secret",
		"https://ether.example/Videos/1/stream?X-Ether-Delivery-Token=grant",
		"https://ether.example/Videos/1/stream?bad=%ZZ",
	}
	for _, raw := range refused {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatalf("parse %q: %v", raw, err)
		}
		if !caps.RequestQueryCredential(u) {
			t.Errorf("caps.RequestQueryCredential(%q) = false, want true", raw)
		}
	}

	allowed := []string{
		"https://ether.example/sessions/media/id/grant/file",
		"https://ether.example/Videos/1/stream?Static=true&MediaSourceId=ms1",
	}
	for _, raw := range allowed {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatalf("parse %q: %v", raw, err)
		}
		if caps.RequestQueryCredential(u) {
			t.Errorf("caps.RequestQueryCredential(%q) = true, want false", raw)
		}
	}
}

type redirectProbePlayback struct {
	*fakePlayback
	link         core.DirectSourceLink
	allow        bool
	previewCalls int
	finalCalls   int
	rangeCalls   int
	lastRange    string
}

func (p *redirectProbePlayback) MediaRedirect(_ context.Context, _ string, _ bool, preview bool, byteRange string) (core.DirectSourceLink, bool) {
	p.lastRange = byteRange
	if preview {
		p.previewCalls++
	} else {
		p.finalCalls++
	}
	if !p.allow {
		return core.DirectSourceLink{}, false
	}
	return p.link, true
}

func (p *redirectProbePlayback) RedirectFailed(string) bool { return false }

func (p *redirectProbePlayback) ServeRange(w http.ResponseWriter, _ *http.Request, _ string) {
	p.rangeCalls++
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("relayed-bytes"))
}

func newDirectDeliveryBroker(t *testing.T, now *time.Time, protocol frontend.Protocol, pb *redirectProbePlayback) (*Broker, string, string) {
	t.Helper()
	viewer := &core.Viewer{ID: 7, Username: "alice"}
	active := func(_ context.Context, id int64) (*core.Viewer, error) {
		if id != viewer.ID {
			return nil, core.ErrUnauthorized
		}
		return viewer, nil
	}
	bus := NewEventBus(nil, active)
	t.Cleanup(bus.Close)
	b, err := NewBroker(BrokerDeps{
		Playback:     pb,
		ActiveViewer: active,
		Lookup: func(_ context.Context, _ *core.Viewer, _ core.Device, key core.RatingKey) (*core.Title, error) {
			return &core.Title{Key: key}, nil
		},
		CanPlay:      func(*core.Viewer, bool, time.Time) bool { return true },
		BitrateLimit: func(*core.Viewer) int { return 0 },
		Progress:     &fakeProgress{},
		OnTimeline:   func(*core.Viewer, core.RatingKey, time.Duration, time.Duration, string) {},
		Events:       bus,
		Now:          func() time.Time { return *now },
	})
	if err != nil {
		t.Fatalf("NewBroker: %v", err)
	}
	t.Cleanup(func() { b.Close(context.Background()) })

	const sessionID = "sess-direct-1"
	const grant = "secret-session-grant-token"
	b.mu.Lock()
	b.sessions[sessionID] = &brokerSession{
		public: frontend.Session{
			ID:       sessionID,
			Protocol: protocol,
			ViewerID: viewer.ID,
			Item:     101,
		},
		grant:    grant,
		playID:   "play-1",
		format:   frontend.StreamDirect,
		decision: core.Decision{Kind: core.DecisionDirectPlay},
		opts:     core.DecideOptions{DirectPlay: true},
	}
	b.mu.Unlock()
	return b, sessionID, grant
}

func TestDirectDeliveryGrantUsesCredentialFreeFirstHop(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	pb := &redirectProbePlayback{
		fakePlayback: &fakePlayback{sessions: map[string]*core.PlaySession{}},
		link:         core.DirectSourceLink{URL: "https://cdn.example/movie.mkv", Edge: "cdn.example"},
		allow:        true,
	}
	b, sessionID, grant := newDirectDeliveryBroker(t, &now, "jellyfin", pb)

	// Hop 1: client hits a mounted /jellyfin/sessions/media/{id}/{grant}/file
	// route (StripPrefix strips /jellyfin from r.URL.Path while RequestURI keeps
	// the mounted wire path).
	req1 := httptest.NewRequest(http.MethodGet, "/jellyfin/sessions/media/"+sessionID+"/"+grant+"/file?ignored=1", nil)
	req1.URL.Path = "/sessions/media/" + sessionID + "/" + grant + "/file"
	req1.Header.Set("Range", "bytes=0-1023")
	rec1 := httptest.NewRecorder()
	b.ServeMediaFor("jellyfin", rec1, req1)

	if rec1.Code != http.StatusTemporaryRedirect {
		t.Fatalf("hop 1 status = %d, want 307", rec1.Code)
	}
	loc1 := rec1.Header().Get("Location")
	if !strings.HasPrefix(loc1, "../direct/") || !strings.HasSuffix(loc1, "/file") {
		t.Fatalf("hop 1 Location = %q, want ../direct/<token>/file", loc1)
	}
	if strings.Contains(loc1, grant) || strings.Contains(loc1, "?") {
		t.Fatalf("hop 1 Location %q must not carry grant or query", loc1)
	}
	if rec1.Header().Get("Cache-Control") != "no-store" || rec1.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("hop 1 headers = Cache-Control:%q Referrer-Policy:%q", rec1.Header().Get("Cache-Control"), rec1.Header().Get("Referrer-Policy"))
	}
	if pb.previewCalls != 1 || pb.finalCalls != 0 {
		t.Fatalf("hop 1 previewCalls=%d finalCalls=%d, want 1/0", pb.previewCalls, pb.finalCalls)
	}

	// Resolving the relative Location against the mounted wire URL keeps /jellyfin
	// and drops both the live session grant and query parameters.
	baseURL, _ := url.Parse("https://ether.example/jellyfin/sessions/media/" + sessionID + "/" + grant + "/file?ignored=1")
	resolved, err := baseURL.Parse(loc1)
	if err != nil {
		t.Fatalf("resolve %q: %v", loc1, err)
	}
	if !strings.HasPrefix(resolved.Path, "/jellyfin/sessions/media/"+sessionID+"/direct/") || !strings.HasSuffix(resolved.Path, "/file") {
		t.Fatalf("resolved hop 2 path = %q", resolved.Path)
	}
	if strings.Contains(resolved.String(), grant) || resolved.RawQuery != "" {
		t.Fatalf("resolved hop 2 URL %q leaked grant or query", resolved.String())
	}
	hopPath := strings.TrimPrefix(resolved.Path, "/jellyfin")

	// Hop 2 with mixed credentials must be refused (404) without redirecting.
	mixed := httptest.NewRequest(http.MethodGet, resolved.Path, nil)
	mixed.URL.Path = hopPath
	mixed.Header.Set("Authorization", "Bearer standing-token")
	recMixed := httptest.NewRecorder()
	b.ServeMediaFor("jellyfin", recMixed, mixed)
	if recMixed.Code != http.StatusNotFound {
		t.Fatalf("hop 2 with Authorization status = %d, want 404", recMixed.Code)
	}

	// Clean Hop 2 consumes the single-use token and redirects to the source.
	req2 := httptest.NewRequest(http.MethodGet, resolved.Path, nil)
	req2.URL.Path = hopPath
	req2.Header.Set("Range", "bytes=0-1023")
	rec2 := httptest.NewRecorder()
	b.ServeMediaFor("jellyfin", rec2, req2)
	if rec2.Code != http.StatusTemporaryRedirect {
		t.Fatalf("hop 2 status = %d, want 307", rec2.Code)
	}
	if got := rec2.Header().Get("Location"); got != pb.link.URL {
		t.Fatalf("hop 2 Location = %q, want %q", got, pb.link.URL)
	}
	if pb.finalCalls != 1 || pb.lastRange != "bytes=0-1023" {
		t.Fatalf("hop 2 finalCalls=%d range=%q", pb.finalCalls, pb.lastRange)
	}

	// Replaying the spent hop token returns 404 (token was consumed before 307).
	replay := httptest.NewRequest(http.MethodGet, resolved.Path, nil)
	replay.URL.Path = hopPath
	recReplay := httptest.NewRecorder()
	b.ServeMediaFor("jellyfin", recReplay, replay)
	if recReplay.Code != http.StatusNotFound {
		t.Fatalf("replayed hop status = %d, want 404", recReplay.Code)
	}
}

func TestDirectDeliveryHopExpiryRelayFallbackAndGrantRefusal(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	pb := &redirectProbePlayback{
		fakePlayback: &fakePlayback{sessions: map[string]*core.PlaySession{}},
		link:         core.DirectSourceLink{URL: "https://cdn.example/movie.mkv", Edge: "cdn.example"},
		allow:        true,
	}
	b, sessionID, grant := newDirectDeliveryBroker(t, &now, "vela", pb)

	// Mint a hop then advance past TTL: expired hop must return 404.
	req1 := httptest.NewRequest(http.MethodGet, "/sessions/media/"+sessionID+"/"+grant+"/file", nil)
	rec1 := httptest.NewRecorder()
	b.ServeMediaFor("vela", rec1, req1)
	if rec1.Code != http.StatusTemporaryRedirect {
		t.Fatalf("hop 1 status = %d, want 307", rec1.Code)
	}
	hopPath := "/sessions/media/" + sessionID + "/" + strings.TrimPrefix(rec1.Header().Get("Location"), "../")
	now = now.Add(directDeliveryHopTTL + time.Second)
	recExpired := httptest.NewRecorder()
	b.ServeMediaFor("vela", recExpired, httptest.NewRequest(http.MethodGet, hopPath, nil))
	if recExpired.Code != http.StatusNotFound {
		t.Fatalf("expired hop status = %d, want 404", recExpired.Code)
	}

	// If MediaRedirect declines on Hop 2 (e.g., second viewer joined), Hop 2
	// seamlessly falls back to relayed bytes instead of failing the player.
	recMint2 := httptest.NewRecorder()
	b.ServeMediaFor("vela", recMint2, httptest.NewRequest(http.MethodGet, "/sessions/media/"+sessionID+"/"+grant+"/file", nil))
	hopPath2 := "/sessions/media/" + sessionID + "/" + strings.TrimPrefix(recMint2.Header().Get("Location"), "../")
	pb.allow = false
	recFallback := httptest.NewRecorder()
	b.ServeMediaFor("vela", recFallback, httptest.NewRequest(http.MethodGet, hopPath2, nil))
	if recFallback.Code != http.StatusOK || recFallback.Body.String() != "relayed-bytes" || pb.rangeCalls != 1 {
		t.Fatalf("hop 2 fallback status=%d body=%q rangeCalls=%d", recFallback.Code, recFallback.Body.String(), pb.rangeCalls)
	}

	// An unexpected wire URL carrying the session grant (not ending in
	// /sessions/media/{id}/{grant}/file) must refuse redirect and relay.
	pb.allow = true
	weird := httptest.NewRequest(http.MethodGet, "/Videos/101/stream?g="+grant, nil)
	weird.URL.Path = "/sessions/media/" + sessionID + "/" + grant + "/file"
	recWeird := httptest.NewRecorder()
	b.ServeMediaFor("vela", recWeird, weird)
	if recWeird.Code != http.StatusOK || recWeird.Body.String() != "relayed-bytes" {
		t.Fatalf("unexpected grant-bearing URL status=%d body=%q, want 200 relay", recWeird.Code, recWeird.Body.String())
	}

	// An alias URL carrying a query credential must refuse redirect and relay.
	credAlias := httptest.NewRequest(http.MethodGet, "/Videos/101/stream?Static=true&api_key=standing-secret", nil)
	credAlias.URL.Path = "/sessions/media/" + sessionID + "/" + grant + "/file"
	recCred := httptest.NewRecorder()
	b.ServeMediaFor("vela", recCred, credAlias)
	if recCred.Code != http.StatusOK || recCred.Body.String() != "relayed-bytes" {
		t.Fatalf("query-credential alias status=%d body=%q, want 200 relay", recCred.Code, recCred.Body.String())
	}
}

func TestMediaBrowserOriginalAliasUsesCredentialFreeHop(t *testing.T) {
	for _, tc := range []struct {
		protocol frontend.Protocol
		path     string
	}{
		{"jellyfin", "/proxy/jellyfin/Videos/item/stream?Static=true&api_key=secret"},
		{"emby", "/proxy/emby/Videos/item/stream.mkv?static=true&api_key=secret"},
		{"emby", "/proxy/emby/sessions/lazy/lazy-secret/file"},
	} {
		t.Run(tc.path, func(t *testing.T) {
			now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
			pb := &redirectProbePlayback{
				fakePlayback: &fakePlayback{sessions: map[string]*core.PlaySession{}},
				link:         core.DirectSourceLink{URL: "https://cdn.example/movie.mkv", Edge: "cdn.example"},
				allow:        true,
			}
			b, id, grant := newDirectDeliveryBroker(t, &now, tc.protocol, pb)
			request := func(mode string) (*httptest.ResponseRecorder, *http.Request) {
				r := httptest.NewRequest(http.MethodGet, tc.path, nil)
				r.URL.Path = "/sessions/media/" + id + "/" + grant + "/file"
				r.Header.Set("Range", "bytes=100-")
				r.Header.Set("Sec-Fetch-Mode", mode)
				out := httptest.NewRecorder()
				b.ServeMediaFor(tc.protocol, out, r)
				return out, r
			}
			browser, _ := request("cors")
			if browser.Code != http.StatusOK || pb.previewCalls != 0 {
				t.Fatalf("CORS read: status=%d preview calls=%d", browser.Code, pb.previewCalls)
			}
			first, r := request("")
			wire, _ := url.Parse(r.RequestURI)
			hop, err := wire.Parse(first.Header().Get("Location"))
			mount := "/proxy/" + string(tc.protocol)
			if first.Code != http.StatusTemporaryRedirect || err != nil ||
				!strings.HasPrefix(hop.Path, mount+"/sessions/media/"+id+"/direct/") ||
				hop.RawQuery != "" || strings.Contains(hop.Path, grant) || strings.Contains(hop.Path, "secret") {
				t.Fatalf("status=%d hop=%v err=%v", first.Code, hop, err)
			}
			next := httptest.NewRequest(http.MethodGet, hop.Path, nil)
			next.URL.Path = strings.TrimPrefix(hop.Path, mount)
			next.Header.Set("Range", r.Header.Get("Range"))
			out := httptest.NewRecorder()
			b.ServeMediaFor(tc.protocol, out, next)
			if out.Code != http.StatusTemporaryRedirect || out.Header().Get("Location") != pb.link.URL || pb.lastRange != "bytes=100-" {
				t.Fatalf("status=%d destination=%q range=%q", out.Code, out.Header().Get("Location"), pb.lastRange)
			}
		})
	}
}
