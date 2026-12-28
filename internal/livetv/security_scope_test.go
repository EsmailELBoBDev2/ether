package livetv

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/egress"
	"github.com/braedonsaunders/ether/internal/safefetch"
)

func TestResourceCredentialOriginAndRedirect(t *testing.T) {
	foreign := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" || r.Header.Get("X-Provider-Secret") != "" || r.Header.Get("Referer") != "" {
			t.Error("source headers or referring URL leaked to foreign origin")
		}
		_, _ = w.Write([]byte("public CDN segment"))
	}))
	defer foreign.Close()
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer secret" || r.Header.Get("X-Provider-Secret") != "secret" {
			t.Error("source headers missing")
		}
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, foreign.URL, http.StatusFound)
			return
		}
		_, _ = w.Write([]byte("origin"))
	}))
	defer origin.Close()
	s := testService(t, Options{HTTPClient: origin.Client()})
	headers := http.Header{"Authorization": {"Bearer secret"}, "X-Provider-Secret": {"secret"}}
	for _, target := range []string{origin.URL, origin.URL + "/redirect?token=secret", foreign.URL} {
		res, err := s.upstreamWithHeaders(context.Background(), target, httptest.NewRequest("GET", "/", nil), headers, origin.URL, streamURLPolicy{})
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != 200 {
			t.Fatalf("%s: %d", target, res.StatusCode)
		}
	}
}

func TestPlaylistForeignResourceDoesNotReceiveSourceHeaders(t *testing.T) {
	foreign := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" || r.Header.Get("X-Provider-Secret") != "" {
			t.Error("foreign resource received source headers")
		}
		_, _ = w.Write([]byte("public segment"))
	}))
	defer foreign.Close()
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer secret" || r.Header.Get("X-Provider-Secret") != "secret" {
			t.Error("source missing headers")
		}
		fmt.Fprintf(w, "#EXTM3U\n#EXTINF:4,\n%s/segment\n", foreign.URL)
	}))
	defer origin.Close()
	s := testService(t, Options{HTTPClient: origin.Client()})
	c, err := s.SaveChannel(context.Background(), Channel{ID: "scope", Number: "1", Name: "scope", Kind: "iptv", Enabled: true, StreamURL: origin.URL + "/index"})
	if err != nil {
		t.Fatal(err)
	}
	ss := &session{ready: true, info: SessionInfo{ID: "scope", UserID: 1, Channel: c}, inputURL: c.StreamURL, inputSource: StreamSource{ID: "primary", URL: c.StreamURL, Enabled: true}, inputHeaders: http.Header{"Authorization": {"Bearer secret"}, "X-Provider-Secret": {"secret"}}, ctx: t.Context()}
	ss.owned = s.acquirePassthrough(t.Context(), ss)
	t.Cleanup(ss.owned.close)
	// This fixture bypasses Tune, which primes the playlist before publishing the session.
	if err := s.awaitOwnedStart(t.Context(), ss); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	s.sessions["scope"] = ss
	s.mu.Unlock()
	req := httptest.NewRequest("GET", "/", nil)
	user := &core.User{ID: 1}
	playlist := httptest.NewRecorder()
	s.ServePlaylist(playlist, req, "scope", user)
	if playlist.Code != 200 || !strings.Contains(playlist.Body.String(), "/relay/0.ts") || strings.Contains(playlist.Body.String(), foreign.URL) {
		t.Fatalf("playlist: %d %s", playlist.Code, playlist.Body.String())
	}
	segment := httptest.NewRecorder()
	s.ServeRelaySegment(segment, req, "scope", 0, user)
	if segment.Code != 200 || segment.Body.String() != "public segment" {
		t.Fatalf("segment: %d %s", segment.Code, segment.Body.String())
	}
}

func TestPublicCDNHTTPRedirectStillWorks(t *testing.T) {
	cdn := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" || r.Header.Get("X-Provider-Secret") != "" {
			t.Error("source headers reached HTTP CDN")
		}
		_, _ = w.Write([]byte("public"))
	}))
	defer cdn.Close()
	origin := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, cdn.URL, http.StatusFound) }))
	defer origin.Close()
	s := testService(t, Options{HTTPClient: origin.Client()})
	res, err := s.upstreamWithHeaders(context.Background(), origin.URL, httptest.NewRequest("GET", "/", nil), http.Header{"Authorization": {"secret"}, "X-Provider-Secret": {"secret"}}, origin.URL, streamURLPolicy{})
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("status %d", res.StatusCode)
	}
}

func TestPluginPlaybackChecksRedirectsAndResources(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("request reached an unlisted playback origin")
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(other.Close)
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, other.URL, http.StatusFound)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(origin.Close)
	const pluginID = "example.channels"
	s := testService(t, Options{HTTPClient: origin.Client()})
	s.SetPluginStreamURLAuthorizer(func(ctx context.Context, id string, u *url.URL, _ *url.URL, _ func(string) bool) (context.Context, bool, bool, error) {
		if id != pluginID || "http://"+u.Host != origin.URL {
			return ctx, false, false, errStreamDestination
		}
		return safefetch.WithTrustedHosts(ctx, []string{u.Host}), true, false, nil
	})
	const sourceID = "channels"
	_, err := s.o.DB.ExecContext(t.Context(), `INSERT INTO livetv_sources(id,data) VALUES(?,?)`, sourceID,
		`{"id":"channels","kind":"plugin:example.channels/channels"}`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.streamPolicy(t.Context(), Channel{SourceID: sourceID}, StreamSource{URL: "plugin://other.channels/open"}); !errors.Is(err, errStreamDestination) {
		t.Fatalf("a stream opener borrowed another plugin's source: %v", err)
	}
	// A merged backup retains the identity of the source it came from.
	policy, err := s.streamPolicy(t.Context(), Channel{}, StreamSource{AuthSourceID: sourceID, URL: origin.URL})
	if err != nil {
		t.Fatal(err)
	}
	in := httptest.NewRequest(http.MethodGet, "/", nil)
	grant := &inputGrant{policy: policy, origin: origin.URL, headers: http.Header{}}
	for name, fetch := range map[string]func(string) (*http.Response, error){
		"input relay": func(raw string) (*http.Response, error) {
			ctx, cancel := context.WithCancel(t.Context())
			t.Cleanup(cancel)
			return s.relayFetchAs(ctx, cancel, grant, raw, in, true)
		},
		"owned passthrough": func(raw string) (*http.Response, error) {
			return s.upstreamWithHeaders(t.Context(), raw, in, nil, origin.URL, policy)
		},
	} {
		t.Run(name, func(t *testing.T) {
			res, err := fetch(origin.URL)
			if err != nil {
				t.Fatal(err)
			}
			res.Body.Close()
			for _, raw := range []string{origin.URL + "/redirect", other.URL + "/segment"} {
				res, err := fetch(raw)
				if res != nil {
					res.Body.Close()
				}
				if !errors.Is(err, errStreamDestination) || Diagnose("test", err).Code != "plugin_network_denied" {
					t.Fatalf("fetch %q: %v", raw, err)
				}
			}
		})
	}
}

func TestPluginStreamRedirectScope(t *testing.T) {
	s := testService(t, Options{})
	ctx := t.Context()
	const sourceID = "panel"
	const origin = "https://panel.example"
	const start = origin + "/root?token=private-start"
	const edge = "https://edge.example"
	headers := http.Header{"Authorization": {"Bearer secret"}, "Cookie": {"secret=1"}, "X-Provider-Secret": {"secret"}, "Referer": {origin + "/private-referrer"}, "User-Agent": {"Player/12"}}
	in := httptest.NewRequest(http.MethodGet, "/", nil)
	in.Header.Set("Range", "bytes=0-99")
	s.SetPluginStreamURLAuthorizer(func(ctx context.Context, _ string, u, root *url.URL, allowCDN func(string) bool) (context.Context, bool, bool, error) {
		approved := allowCDN != nil && allowCDN(u.Hostname())
		if approved || u.Hostname() == "panel.example" || root != nil && allowCDN(root.Hostname()) {
			return ctx, true, approved, nil
		}
		return ctx, false, false, errStreamDestination
	})
	_, err := s.o.DB.ExecContext(ctx, "INSERT INTO livetv_sources(id,data) VALUES(?,?)", sourceID,
		`{"id":"panel","kind":"plugin:example.channels/channels","playbackCdnDomains":["panel.example"]}`)
	if err != nil {
		t.Fatal(err)
	}
	input := StreamSource{AuthSourceID: sourceID, URL: start}
	if _, _, err := s.resolveStreamSource(ctx, Channel{}, &input); err != nil {
		t.Fatal(err)
	}
	policy := *input.resolvedPolicy
	var seen []string
	s.pluginStreamClient = &http.Client{Transport: lifecycleTransport(func(req *http.Request) (*http.Response, error) {
		seen = append(seen, req.URL.Path)
		for _, name := range []string{"Authorization", "Cookie", "X-Provider-Secret"} {
			if (req.Header.Get(name) != "") != (req.URL.Path == "/root" || req.URL.Path == "/same") {
				t.Errorf("%s: unexpected %s", req.URL.Path, name)
			}
		}
		wantReferer := ""
		if req.URL.Path == "/root" || req.URL.Path == "/same" {
			wantReferer = origin + "/private-referrer"
		}
		if req.Header.Get("Referer") != wantReferer {
			t.Errorf("%s: referrer did not stay scoped", req.URL.Path)
		}
		if req.URL.User != nil || req.Header.Get("User-Agent") != "Player/12" || req.Header.Get("Range") != "bytes=0-99" {
			t.Errorf("%s: URL userinfo, user agent or range was mishandled", req.URL.Path)
		}
		location := map[string]string{
			"/root": "/same", "/same": "https://user:private-password@edge.example/edge?token=private-edge",
			"/edge": origin + "/return",
		}[req.URL.Path]
		res := &http.Response{Request: req, Header: make(http.Header), Body: http.NoBody, StatusCode: http.StatusNoContent}
		if location != "" {
			res.Header.Set("Location", location)
			res.StatusCode = http.StatusFound
		}
		return res, nil
	})}
	run := func(fetch func() (*http.Response, error)) {
		t.Helper()
		seen = nil
		res, err := fetch()
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if got := strings.Join(seen, ","); got != "/root,/same,/edge,/return" {
			t.Fatalf("wrong provider requests: %s", got)
		}
	}
	run(func() (*http.Response, error) {
		return s.upstreamWithHeaders(ctx, start, in, headers, start, policy)
	})
	run(func() (*http.Response, error) {
		child, cancel := context.WithCancel(ctx)
		defer cancel()
		g := &inputGrant{policy: policy, origin: relayOrigin(policy.start), headers: headers}
		return s.relayFetchAs(child, cancel, g, start, in, true)
	})
	seen = nil
	if _, err := s.upstreamWithHeaders(ctx, edge+"/edge", in, headers, start, policy); !errors.Is(err, errStreamDestination) || len(seen) != 0 {
		t.Fatalf("direct resource used redirect scope: %v (%d provider requests)", err, len(seen))
	}
}

func TestPluginStreamRedirectStopsAndHidesURLs(t *testing.T) {
	const start = "https://panel.example/0?token=private-start"
	for _, mode := range []string{"loop", "limit", "malformed", "disabled"} {
		t.Run(mode, func(t *testing.T) {
			s := testService(t, Options{})
			ctx := t.Context()
			disabled := false
			policy := streamURLPolicy{
				pluginID: "example.channels",
				source: func(context.Context) (Source, error) {
					return Source{Disabled: disabled}, nil
				},
				authorize: func(ctx context.Context, _ string, u, start *url.URL, _ func(string) bool) (context.Context, bool, bool, error) {
					return ctx, true, true, nil
				},
			}
			if err := policy.bindStart(ctx, start); err != nil {
				t.Fatal(err)
			}
			requests := 0
			s.pluginStreamClient = &http.Client{Transport: lifecycleTransport(func(req *http.Request) (*http.Response, error) {
				requests++
				location := fmt.Sprintf("https://edge.example/%d?token=private-edge", requests)
				switch mode {
				case "loop":
					location = start
				case "malformed":
					location = "http://%zz/private-edge"
				case "disabled":
					disabled = true
				}
				return &http.Response{Request: req, Header: http.Header{"Location": {location}}, Body: http.NoBody, StatusCode: http.StatusFound}, nil
			})}
			res, err := s.upstreamWithHeaders(ctx, start, httptest.NewRequest(http.MethodGet, "/", nil), nil, start, policy)
			if res != nil {
				res.Body.Close()
			}
			if err == nil || strings.Contains(err.Error(), "private-") || strings.Contains(fmt.Sprintf("%+v", errors.Unwrap(err)), "private-") {
				t.Fatalf("expected a sanitized error: %v", err)
			}
			want := map[string]int{"loop": 1, "limit": 10, "malformed": 3, "disabled": 1}[mode]
			if requests != want {
				t.Fatalf("%d requests, expected %d", requests, want)
			}
		})
	}
}

func TestPluginStreamRedirectProxyDNS(t *testing.T) {
	t.Setenv("NO_PROXY", "bypass.edge.example")
	t.Setenv("no_proxy", "")
	previous := egress.Current()
	t.Cleanup(func() { egress.Set(previous) })
	var proxyRequests, startLookups, privateLookups, bypassLookups atomic.Int64
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		proxyRequests.Add(1)
		switch req.URL.Hostname() + req.URL.Path {
		case "panel.example/live":
			http.Redirect(w, req, "http://first.edge.example/stream", http.StatusFound)
		case "first.edge.example/stream":
			http.Redirect(w, req, "http://second.edge.example/stream", http.StatusFound)
		case "second.edge.example/stream":
			_, _ = io.WriteString(w, "media from proxy-only names")
		case "panel.example/private":
			http.Redirect(w, req, "http://first.edge.example/private", http.StatusFound)
		case "first.edge.example/private":
			http.Redirect(w, req, "http://private.edge.example/stream", http.StatusFound)
		case "panel.example/bypass":
			http.Redirect(w, req, "http://bypass.edge.example/stream", http.StatusFound)
		case "panel.example/pinned":
			http.Redirect(w, req, "http://known.edge.example/stream", http.StatusFound)
		case "192.0.2.7/stream":
			_, _ = io.WriteString(w, "media from the pinned address")
		default:
			t.Errorf("proxy received an unexpected destination: %s", req.URL.Hostname())
			w.WriteHeader(http.StatusBadGateway)
		}
	}))
	t.Cleanup(proxy.Close)
	proxyURL, err := url.Parse(proxy.URL)
	if err != nil {
		t.Fatal(err)
	}
	egress.Set(egress.Policy{Enabled: true, LiveTV: true, Proxy: proxyURL})
	lookupFailure := &net.DNSError{Err: "no local answer", IsNotFound: true}
	guard := &safefetch.Guard{LookupIP: func(_ context.Context, host string) ([]netip.Addr, error) {
		switch host {
		case "panel.example":
			startLookups.Add(1)
		case "private.edge.example":
			privateLookups.Add(1)
			return []netip.Addr{netip.MustParseAddr("192.0.2.7"), netip.MustParseAddr("10.1.2.3")}, lookupFailure
		case "known.edge.example":
			return []netip.Addr{netip.MustParseAddr("192.0.2.7")}, nil
		case "bypass.edge.example":
			bypassLookups.Add(1)
		}
		return nil, lookupFailure
	}}
	s := testService(t, Options{})
	s.pluginStreamClient = guard.Client(egress.Client(egress.CapLiveTV, 0))
	t.Cleanup(s.pluginStreamClient.CloseIdleConnections)
	in := httptest.NewRequest(http.MethodGet, "/", nil)
	fetch := func(path string) (string, error) {
		t.Helper()
		ctx := t.Context()
		raw := "http://panel.example" + path
		policy := streamURLPolicy{
			pluginID: "example.channels",
			authorize: func(ctx context.Context, _ string, u, start *url.URL, _ func(string) bool) (context.Context, bool, bool, error) {
				approved := u.Hostname() == "panel.example"
				if !approved && start == nil {
					return ctx, false, false, errStreamDestination
				}
				return safefetch.WithLinkLocalBlocked(ctx), true, approved, nil
			},
		}
		if err := policy.bindStart(ctx, raw); err != nil {
			t.Fatal(err)
		}
		res, err := s.upstreamWithHeaders(ctx, raw, in, nil, raw, policy)
		if err != nil {
			return "", err
		}
		defer res.Body.Close()
		body, err := io.ReadAll(res.Body)
		return string(body), err
	}
	if body, err := fetch("/live"); err != nil || body != "media from proxy-only names" || startLookups.Load() != 0 || proxyRequests.Load() != 3 {
		t.Fatalf("proxy-only chain: body=%q err=%v start lookups=%d proxy requests=%d", body, err, startLookups.Load(), proxyRequests.Load())
	}
	if _, err := fetch("/private"); !errors.Is(err, errStreamDestination) || privateLookups.Load() != 1 || proxyRequests.Load() != 5 {
		t.Fatalf("second redirect with private DNS: err=%v lookups=%d proxy requests=%d", err, privateLookups.Load(), proxyRequests.Load())
	}
	if body, err := fetch("/pinned"); err != nil || body != "media from the pinned address" || proxyRequests.Load() != 7 {
		t.Fatalf("public local DNS: body=%q err=%v proxy requests=%d", body, err, proxyRequests.Load())
	}
	checkBypass := func() {
		t.Helper()
		before, lookups := proxyRequests.Load(), bypassLookups.Load()
		if _, err := fetch("/bypass"); err == nil || bypassLookups.Load() == lookups || proxyRequests.Load()-before != bypassLookups.Load()-lookups {
			t.Fatalf("NO_PROXY target: err=%v lookups=%d proxy attempts=%d", err, bypassLookups.Load()-lookups, proxyRequests.Load()-before)
		}
	}
	checkBypass()
	egress.Set(egress.PolicyFrom(config.Outbound{Enabled: true, LiveTV: true, URL: proxy.URL, Rules: []config.OutboundRule{
		{Host: "bypass.edge.example", Proxy: proxy.URL},
	}}))
	checkBypass()
	egress.Set(egress.Policy{})
	before := proxyRequests.Load()
	if _, err := fetch("/live"); err == nil || startLookups.Load() == 0 || proxyRequests.Load() != before {
		t.Fatalf("failed DNS without a proxy: err=%v start lookups=%d proxy requests=%d", err, startLookups.Load(), proxyRequests.Load()-before)
	}
}
