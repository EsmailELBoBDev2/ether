package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/egress"
	"github.com/braedonsaunders/ether/internal/httpclient"
	"github.com/braedonsaunders/ether/internal/releaseparse"
	"github.com/braedonsaunders/ether/internal/resolver"
	"github.com/braedonsaunders/ether/internal/tmdb"
)

const raisingDionTVmaze = `{"externals":{"thetvdb":335985,"imdb":"tt7826108"}}`

func TestTVmazeVerificationCache(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		ttl    time.Duration
	}{
		{"match", http.StatusOK, tvmazeMatchTTL},
		{"missing", http.StatusNotFound, tvmazeUnverifiedTTL},
		{"upstream error", http.StatusServiceUnavailable, tvmazeUnverifiedTTL},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var hits atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				if r.UserAgent() != httpclient.UserAgent() {
					t.Errorf("unexpected user agent %q", r.UserAgent())
				}
				w.WriteHeader(tc.status)
				if tc.status == http.StatusOK {
					fmt.Fprint(w, raisingDionTVmaze)
				}
			}))
			defer srv.Close()

			var v tvmazeVerification
			var callers sync.WaitGroup
			start := time.Now()
			for range 24 {
				callers.Go(func() {
					err := v.verify(t.Context(), srv.URL, 335985, "tt7826108")
					if (err == nil) != (tc.status == http.StatusOK) {
						t.Errorf("verdict = %v for HTTP %d", err, tc.status)
					}
				})
			}
			callers.Wait()
			if got := hits.Load(); got != 1 {
				t.Fatalf("concurrent lookups made %d requests, want 1", got)
			}
			key := tvmazeKey{tvdb: 335985, imdb: "tt7826108"}
			entry, ok := v.verdicts.Get(key)
			if !ok || entry.expires.Before(start.Add(tc.ttl)) || entry.expires.After(time.Now().Add(tc.ttl)) {
				t.Fatalf("invalid expiration %v, want TTL %v", entry.expires, tc.ttl)
			}
			entry.expires = time.Now().Add(-time.Second)
			v.verdicts.Add(key, entry)
			_ = v.verify(t.Context(), srv.URL, key.tvdb, key.imdb)
			if got := hits.Load(); got != 2 {
				t.Fatalf("expired verdict: %d requests, want 2", got)
			}
		})
	}
}

func TestTVmazeVerificationUsesMetadataProxy(t *testing.T) {
	previous := egress.Current()
	t.Cleanup(func() { egress.Set(previous) })
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Host != "tvmaze.invalid" {
			t.Errorf("proxied host = %q", r.URL.Host)
		}
		fmt.Fprint(w, raisingDionTVmaze)
	}))
	defer proxy.Close()
	proxyURL, err := url.Parse(proxy.URL)
	if err != nil {
		t.Fatal(err)
	}
	egress.Set(egress.Policy{Enabled: true, Proxy: proxyURL, Metadata: true})
	var v tvmazeVerification
	if err := v.verify(t.Context(), "http://tvmaze.invalid", 335985, "tt7826108"); err != nil {
		t.Fatal(err)
	}
}

func TestTVmazeVerificationTimeoutStaysUnverified(t *testing.T) {
	var hits atomic.Int32
	entered := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) == 1 {
			close(entered)
		}
		<-r.Context().Done()
	}))
	defer srv.Close()

	var v tvmazeVerification
	ctx, cancel := context.WithCancel(t.Context())
	caller := make(chan error, 1)
	go func() { caller <- v.verify(ctx, srv.URL, 335985, "tt7826108") }()
	select {
	case <-entered:
	case err := <-caller:
		cancel()
		t.Fatalf("lookup finished before reaching fixture: %v", err)
	}
	cancel()
	if err := <-caller; !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled caller = %v", err)
	}
	if err := v.verify(t.Context(), srv.URL, 335985, "tt7826108"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("upstream timeout = %v", err)
	}
	if err := v.verify(t.Context(), srv.URL, 335985, "tt7826108"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("cached upstream timeout = %v", err)
	}
	if got := hits.Load(); got != 1 {
		t.Fatalf("timeout lookups made %d requests, want 1", got)
	}
}

type tvmazeTestIndexer struct{ detailQueryIndexer }

func (tvmazeTestIndexer) FetchNZB(context.Context, core.Release) ([]byte, error) {
	return []byte("fixture payload"), nil
}
func (tvmazeTestIndexer) Check(context.Context, []byte) (bool, error) { return true, nil }

func TestResolveRaisingDionWithLegacyTVDBAndIMDb(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusServiceUnavailable} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			var lookups atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/tv/93392":
					fmt.Fprint(w, `{"id":93392,"external_ids":{"imdb_id":"tt7826108","tvdb_id":473968}}`)
				case "/lookup/shows":
					lookups.Add(1)
					if r.URL.Query().Get("thetvdb") != "335985" {
						t.Errorf("unexpected TVmaze lookup %s", r.URL)
					}
					w.WriteHeader(status)
					if status == http.StatusOK {
						fmt.Fprint(w, raisingDionTVmaze)
					}
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			a := &App{tmdb: tmdb.New("test-key", quietLog(), tmdb.WithBaseURL(srv.URL), tmdb.WithMaxRetries(0))}
			idx := tvmazeTestIndexer{}
			for i := range 24 {
				const name = "Raising.Dion.S01E09.ISSUE.109.Storm.Killer.2160p.NF.WEB-DL.DDP5.1.Atmos.H.265-POWER"
				id := fmt.Sprint(i)
				tvdb := int64(335985)
				if i > 15 {
					tvdb += int64(i) // Distinct conflicts share the same lookup budget.
				}
				idx.releases = append(idx.releases, core.Release{ID: id, GUID: id, Name: name, Indexer: "fixture", Size: 2 << 30, Info: releaseparse.Parse(name), TitleIDs: core.IDs{TVDB: tvdb, IMDB: "tt7826108"}})
			}
			s := resolver.New(idx, idx, nil, config.Defaults(""), resolver.Options{
				Logger: quietLog(),
				VerifyTitleIDs: func(ctx context.Context, kind core.MediaType, reported, expected core.IDs) (resolver.TitleIDVerdict, error) {
					return a.verifyTitleIDsWithTVmaze(ctx, kind, reported, expected, srv.URL)
				},
			})
			defer s.Close()

			episode := &core.Title{
				Key: core.EpisodeKey(93392, 1, 9), Type: core.TypeEpisode, Title: "ISSUE #109: Storm Killer",
				ShowKey: core.ShowKey(93392), ShowTitle: "Raising Dion", ShowYear: 2019, Season: 1, Episode: 9,
				ShowIDs: core.IDs{TMDB: 93392, TVDB: 473968, IMDB: "tt7826108"},
			}
			res, err := s.Resolve(t.Context(), core.ResolveRequest{Title: episode, Client: core.ClientCaps{MaxHeight: 2160, VideoCodecs: []string{"hevc"}}})
			if status == http.StatusOK {
				if err != nil || res == nil || res.Release.TitleIDs != episode.ShowIDs || res.Release.Info.Height != 2160 {
					t.Fatalf("Resolve = %+v, %v", res, err)
				}
			} else if !errors.Is(err, core.ErrNotAvailable) {
				t.Fatalf("Resolve with TVmaze unavailable = %+v, %v", res, err)
			}
			if got := lookups.Load(); got != 1 {
				t.Fatalf("TVmaze requests = %d, want 1", got)
			}
		})
	}
}
