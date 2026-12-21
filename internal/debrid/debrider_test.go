package debrid

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

func debriderFixtureResult(hash, name string) map[string]any {
	media := url.URL{Scheme: "https", Host: "debrider.app", Path: debriderPath + hash + "/" + name,
		RawQuery: url.Values{"api_key": {testKey}}.Encode()}
	return map[string]any{"cached": true, "files": []map[string]any{
		{"name": name, "size": 4096, "download_link": media.String()},
	}}
}

func TestDebriderProviderContract(t *testing.T) {
	cold := strings.Repeat("cd", 20)
	var requests atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Header.Get("Authorization") != "Bearer "+testKey || r.URL.RawQuery != "" {
			t.Error("API request did not use header-only authentication")
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1"+debriderAccount:
			fmt.Fprint(w, `{"id":"abc-123","subscription":{"status":"trialing"}}`)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1"+debriderLookup:
			var request struct{ Data []string }
			if r.Header.Get("Content-Type") != "application/json" || json.NewDecoder(r.Body).Decode(&request) != nil {
				t.Error("invalid lookup request")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			slices.Reverse(request.Data)
			var rows []map[string]any
			for _, h := range request.Data {
				switch h {
				case testHash:
					rows = append(rows, debriderFixtureResult(testHash, "movie.mkv"))
				case cold:
					rows = append(rows, map[string]any{"cached": false})
				default:
					t.Error("lookup sent anything beyond the requested v1 hashes")
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"result": rows})
		default:
			t.Errorf("unexpected account operation: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer api.Close()
	pc := config.DebridProvider{ID: "db", Kind: config.DebridDebrider, Enabled: true, APIKey: testKey}
	db := store.OpenTest(t)
	svc := NewService(config.Debrid{Providers: []config.DebridProvider{pc}, RemoveUncached: true}, Options{
		DB: db, ProviderOptions: fastOpts(api.URL + "/api/v1"),
	})
	t.Cleanup(svc.Close)
	ctx := t.Context()
	if err := svc.Test(ctx, pc); err != nil {
		t.Fatal(err)
	}
	hits, files, complete := svc.CheckCachedFiles(ctx, []string{testHash, cold})
	if !hits[testHash] || hits[cold] || complete || len(files[testHash]) != 1 ||
		files[testHash][0][0].Path != "movie.mkv" || files[testHash][0][0].Link != "" {
		t.Fatalf("reordered cache response: %v %v %t", hits, files, complete)
	}
	rel := core.Release{ID: "debrider-movie", Protocol: core.ProtocolTorrent, InfoHash: testHash, Name: "Movie.mkv", Private: true,
		MagnetURL: bareMagnet(testHash) + "&tr=https%3A%2F%2Ftracker.example%2Fprivate-key%2Fannounce"}
	raw, err := svc.Acquire(core.WithExplicitPlay(ctx), rel)
	if err != nil {
		t.Fatal(err)
	}
	p, err := DecodePayload(raw)
	wantURL := "https://debrider.app" + debriderPath + testHash + "/movie.mkv"
	if err != nil || p.URL != wantURL || p.Link != "" || p.TorrentID != "" || directKind(p) || strings.Contains(string(raw), testKey) {
		t.Fatalf("incorrect provider playback payload: kind=%q path=%q err=%v", p.Kind, p.Path, err)
	}
	if refreshed, err := svc.Refresh(ctx, p, true); err != nil || refreshed.URL != wantURL {
		t.Fatalf("resume failed: %v", err)
	}
	var opened atomic.Int32
	media := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		status := http.StatusFound
		body := ""
		h := http.Header{}
		switch req.URL.Host {
		case "debrider.app":
			if req.URL.Query().Get("api_key") != testKey {
				t.Error("initial media request missed provider authorization")
			}
			h.Set("Location", "https://delivery.example/file")
		case "delivery.example":
			opened.Add(1)
			if req.Referer() != "" || req.URL.RawQuery != "" || req.Header.Get("Authorization") != "" {
				t.Error("credential crossed a media redirect")
			}
			body = strings.Repeat("x", 4096)
			status = http.StatusPartialContent
			h.Set("Content-Range", "bytes 0-4095/4096")
		default:
			t.Errorf("unexpected media host %q", req.URL.Host)
		}
		return &http.Response{Request: req, StatusCode: status, Header: h, ContentLength: int64(len(body)), Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	e := newFixtureEngine(svc, EngineOptions{HTTPClient: media, HedgeClient: media, HedgeDelay: -1})
	t.Cleanup(func() { e.Close() })
	src, err := e.Open(ctx, rel.ID, raw)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	byteAt := make([]byte, 1)
	if n, err := src.(*httpSource).ReadAtContext(ctx, byteAt, 0); n != 1 || err != nil || string(byteAt) != "x" || opened.Load() == 0 {
		t.Fatalf("server-relayed range = %d %q %v", n, byteAt, err)
	}
	coldRel := core.Release{ID: "debrider-miss", Protocol: core.ProtocolTorrent, InfoHash: cold, Name: "Cold.mkv"}
	if _, err = svc.QueueDownload(ctx, coldRel); !errors.Is(err, core.ErrDownloadRefused) || errors.Is(err, core.ErrDownloadQueued) {
		t.Fatalf("cache-only queue result: %v", err)
	}
	before := requests.Load()
	got := svc.ObserveKeepAccounts(ctx, obsClock)
	if len(got) != 1 || got[0].Coverage != CoverageUnsupported || got[0].CanProveAbsence() ||
		!errors.Is(svc.SetKeepAdds(true, config.DebridDebrider), ErrKeepUnmeasured) {
		t.Fatalf("Keep capability: %+v", got)
	}
	if err := svc.active()[0].p.Remove(ctx, "external-task"); !errors.Is(err, ErrUnsupported) || requests.Load() != before {
		t.Fatalf("an unsupported account operation reached Debrider: %v", err)
	}
	var claims int
	if err := db.QueryRow("SELECT COUNT(*) FROM debrid_claims").Scan(&claims); err != nil || claims != 0 {
		t.Fatalf("unexpected claims: %d %v", claims, err)
	}
}

func TestDebriderRejectsUnboundCacheFiles(t *testing.T) {
	for _, tc := range []struct{ name, uri string }{
		{"wrong torrent", "https://debrider.app" + debriderPath + strings.Repeat("cd", 20) + "/movie.mkv?api_key=" + testKey},
		{"other host", "https://example.org" + debriderPath + testHash + "/movie.mkv?api_key=" + testKey},
		{"changed key", "https://debrider.app" + debriderPath + testHash + "/movie.mkv?api_key=other"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprintf(w, `{"result":[{"cached":true,"files":[{"name":"movie.mkv","size":4096,"download_link":%q}]}]}`, tc.uri)
			}))
			defer api.Close()
			p := newDebrider(testKey, fastOpts(api.URL))
			if got, err := p.CheckCached(t.Context(), []string{testHash}); err != nil || len(got) != 0 {
				t.Fatalf("unbound file establishes cache: %v %v", got, err)
			}
			if link, err := p.Link(t.Context(), Handle{InfoHash: testHash, Size: 4096, Path: "movie.mkv"}); !errors.Is(err, ErrTransient) || link.URL != "" {
				t.Fatalf("unbound file can play: %v", err)
			}
		})
	}
}

func TestDebriderRefusesCredentialInRedirectTarget(t *testing.T) {
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "debrider.app" {
			t.Error("client followed a redirect carrying the account key")
		}
		h := http.Header{"Location": {"https://delivery.example/file?forwarded=" + url.QueryEscape(testKey)}}
		return &http.Response{Request: r, StatusCode: http.StatusFound, Header: h, Body: http.NoBody}, nil
	})}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://debrider.app"+debriderPath+testHash+"/movie.mkv", nil)
	if err != nil {
		t.Fatal(err)
	}
	auth, err := debriderMediaClient(client, req, testKey)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := auth.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("redirect status %d", resp.StatusCode)
	}
}
