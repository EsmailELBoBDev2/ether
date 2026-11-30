package debrid

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

// fakeDebridge serves the three assumed endpoints with switchable
// cache/streams states.
type fakeDebridge struct {
	cacheStatus string // cached, not_cached, degraded, transient
	ttl         *int64
	topStatus   string // whole-answer status word, "" = none
	reverse     bool   // serve files in reverse torrent order
	streamsHits atomic.Int64
}

func (f *fakeDebridge) handler(t *testing.T) http.Handler {
	t.Helper()
	mux := http.NewServeMux()
	auth := func(w http.ResponseWriter, r *http.Request) bool {
		if r.Header.Get("Authorization") != "Bearer "+testKey {
			w.WriteHeader(http.StatusUnauthorized)
			fmt.Fprint(w, `{"error":"invalid token"}`)
			return false
		}
		return true
	}
	mux.HandleFunc("POST /v1/cache/check", func(w http.ResponseWriter, r *http.Request) {
		if !auth(w, r) {
			return
		}
		var in struct {
			Hashes []string `json:"hashes"`
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil || len(in.Hashes) == 0 {
			t.Errorf("cache/check body: %v %+v", err, in)
		}
		results := make([]map[string]any, 0, len(in.Hashes))
		for _, h := range in.Hashes {
			m := map[string]any{"hash": h, "status": f.cacheStatus, "cached": f.cacheStatus == "cached"}
			if f.ttl != nil {
				m["ttl_seconds"] = *f.ttl
			}
			results = append(results, m)
		}
		out := map[string]any{"results": results}
		if f.topStatus != "" {
			out["status"] = f.topStatus
		}
		_ = json.NewEncoder(w).Encode(out)
	})
	mux.HandleFunc("POST /v1/streams", func(w http.ResponseWriter, r *http.Request) {
		if !auth(w, r) {
			return
		}
		f.streamsHits.Add(1)
		files := []map[string]any{
			{"name": "Movie.2024/Movie.2024.1080p.mkv", "size": 4000000000, "url": "https://cdn.example/movie.mkv"},
			{"name": "Movie.2024/Sample/sample.mkv", "size": 30000000, "url": "https://cdn.example/sample.mkv"},
		}
		if f.reverse {
			files[0], files[1] = files[1], files[0]
		}
		out := map[string]any{"files": files}
		if f.topStatus != "" {
			out["status"] = f.topStatus
		}
		_ = json.NewEncoder(w).Encode(out)
	})
	mux.HandleFunc("GET /v1/account", func(w http.ResponseWriter, r *http.Request) {
		if !auth(w, r) {
			return
		}
		fmt.Fprint(w, `{"username":"alice","premium":true,"expires_at":"2999-01-01T00:00:00Z"}`)
	})
	return mux
}

func TestDebridgeCacheVerdicts(t *testing.T) {
	ctx := context.Background()
	ttl60 := int64(60)
	cases := []struct {
		name  string
		f     *fakeDebridge
		state CacheState
		ttl   time.Duration
	}{
		{"cached with ttl", &fakeDebridge{cacheStatus: "cached", ttl: &ttl60}, CacheCached, time.Minute},
		{"not cached", &fakeDebridge{cacheStatus: "not_cached"}, CacheNotCached, -1},
		{"degraded is unknown", &fakeDebridge{cacheStatus: "degraded"}, CacheUnknown, -1},
		{"transient is unknown", &fakeDebridge{cacheStatus: "transient"}, CacheUnknown, -1},
		{"unrecognised status is unknown", &fakeDebridge{cacheStatus: "frobulating"}, CacheUnknown, -1},
		{"top-level degraded is unknown", &fakeDebridge{cacheStatus: "cached", topStatus: "degraded"}, CacheUnknown, -1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(tc.f.handler(t))
			defer srv.Close()
			p := newDebridge(testKey, fastOpts(srv.URL))
			verdicts, err := p.checkCachedVerdicts(ctx, []string{testHash})
			if err != nil {
				t.Fatal(err)
			}
			v, ok := verdicts[testHash]
			if tc.state == CacheUnknown {
				// Unknown per entry is present as CacheUnknown or
				// omitted entirely when the whole answer degraded.
				if ok && v.State != CacheUnknown {
					t.Fatalf("state %v, want unknown", v.State)
				}
			} else if !ok || v.State != tc.state || v.TTL != tc.ttl {
				t.Fatalf("verdict %+v ok=%v", v, ok)
			}
			// The bool map must omit unknowns, never report false.
			res, err := p.CheckCached(ctx, []string{testHash})
			if err != nil {
				t.Fatal(err)
			}
			if got := VerdictOf(res, testHash); got != tc.state {
				t.Fatalf("CheckCached verdict %v, want %v (map %v)", got, tc.state, res)
			}
		})
	}

	// ttl_seconds: 0 is preserved as an explicit zero TTL.
	zero := int64(0)
	srv := httptest.NewServer((&fakeDebridge{cacheStatus: "cached", ttl: &zero}).handler(t))
	defer srv.Close()
	p := newDebridge(testKey, fastOpts(srv.URL))
	verdicts, err := p.checkCachedVerdicts(ctx, []string{testHash})
	if err != nil || verdicts[testHash].TTL != 0 || verdicts[testHash].State != CacheCached {
		t.Fatalf("ttl0 verdict %+v err %v", verdicts[testHash], err)
	}
}

func TestDebridgeAcquireAndLinkMatchByName(t *testing.T) {
	ctx := context.Background()
	f := &fakeDebridge{cacheStatus: "cached", reverse: true}
	srv := httptest.NewServer(f.handler(t))
	defer srv.Close()
	p := newDebridge(testKey, fastOpts(srv.URL))

	// Choose by index 0 in canonical order: path sorting puts
	// Movie.2024/Movie... before Movie.2024/Sample..., even though the
	// server sent the sample first.
	req := acquireReq(true)
	req.Choose = func(files []File) (File, error) {
		i := 0
		return ChooseFile(files, &core.ReleaseTarget{FileIndex: &i, AllowNonVideo: true})
	}
	acq, err := p.Acquire(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if acq.File.Path != "Movie.2024/Movie.2024.1080p.mkv" || acq.TorrentID != testHash || acq.Added {
		t.Fatalf("acquired %+v", acq)
	}

	// Link resolves by name/size even when the server now answers in
	// the other order.
	f.reverse = false
	link, err := p.Link(ctx, Handle{TorrentID: testHash, Path: "Movie.2024/Sample/sample.mkv", Size: 30000000, InfoHash: testHash})
	if err != nil {
		t.Fatal(err)
	}
	if link.URL != "https://cdn.example/sample.mkv" || link.Size != 30000000 {
		t.Fatalf("link %+v", link)
	}

	if a, err := p.Account(ctx); err != nil || a.User != "alice" || !a.Premium {
		t.Fatalf("account %+v err %v", a, err)
	}
	if _, err := newDebridge("bad", fastOpts(srv.URL)).Account(ctx); !errors.Is(err, ErrAuth) {
		t.Fatalf("bad token: %v", err)
	}
	if err := p.Remove(ctx, testHash); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Find(ctx, testHash); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("Find: %v", err)
	}
}

// Cached-only acquire must not call /v1/streams for an unknown or
// not-cached verdict, and unknown must surface as transient, never as
// not cached.
func TestDebridgeAcquireCachedOnlyGatesOnVerdict(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		status string
		want   error
	}{
		{"not_cached", core.ErrNotCached},
		{"degraded", ErrTransient},
		{"transient", ErrTransient},
	} {
		f := &fakeDebridge{cacheStatus: tc.status}
		srv := httptest.NewServer(f.handler(t))
		p := newDebridge(testKey, fastOpts(srv.URL))
		_, err := p.Acquire(ctx, acquireReq(true))
		srv.Close()
		if !errors.Is(err, tc.want) {
			t.Fatalf("%s: %v, want %v", tc.status, err, tc.want)
		}
		if tc.want == ErrTransient && errors.Is(err, core.ErrNotCached) {
			t.Fatalf("%s: transient misreported as not cached", tc.status)
		}
		if f.streamsHits.Load() != 0 {
			t.Fatalf("%s: streams called %d times", tc.status, f.streamsHits.Load())
		}
	}
}
