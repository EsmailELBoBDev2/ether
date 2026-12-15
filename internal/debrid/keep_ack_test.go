package debrid

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/clusterbus"
	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

// Use separate adapter caches so the second node must recover the ID from
// the cluster claim. No list is allowed to rescue a lost add response.
func TestKeepAcknowledgedAdd(t *testing.T) {
	for _, kind := range []string{config.DebridTorBox, config.DebridRealDebrid} {
		for _, remote := range []bool{false, true} {
			name := "local"
			if remote {
				name = "remote"
			}
			t.Run(kind+"/"+name, func(t *testing.T) {
				clock := newClock()
				tb := &fakeTorBox{cached: true}
				rd := &fakeRD{cached: true}
				handler := tb.handler(t)
				id := "77"
				if kind == config.DebridRealDebrid {
					handler = rd.handler(t)
					id = "T1"
				}
				var posts atomic.Int32
				var limited atomic.Bool
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.Method == http.MethodPost {
						posts.Add(1)
					}
					if r.URL.Path == "/torrents/mylist" && r.URL.Query().Get("id") == "77" && limited.CompareAndSwap(false, true) {
						w.Header().Set("Retry-After", "30")
						w.WriteHeader(http.StatusTooManyRequests)
						return
					}
					handler.ServeHTTP(w, r)
				}))
				defer srv.Close()
				opts := fastOpts(srv.URL)
				opts.Now = clock.now
				newAdapter := func() (Provider, *accountPacer) {
					if kind == config.DebridTorBox {
						p := newTorBox(testKey, opts)
						return p, p.api
					}
					p := newRealDebrid(testKey, opts)
					return p, p.pace
				}
				provider, pace := newAdapter()
				acquire := func(ctx context.Context, req AcquireRequest) (*Acquired, error) {
					req.provider = provider
					if kind == config.DebridTorBox {
						return pace.acquireRemembered(ctx, req, clock.now, provider.Acquire)
					}
					return provider.Acquire(ctx, req)
				}
				keep := core.WithKeepAdd(t.Context())
				play := core.WithExplicitPlay(t.Context())
				var a, b *Service
				if remote {
					db := store.OpenTest(t)
					hub := clusterbus.NewHub()
					node := func(name string) *Service {
						cfg := config.Debrid{Providers: []config.DebridProvider{{ID: "account", Kind: kind, Enabled: true, APIKey: testKey}}}
						s := NewService(cfg, Options{DB: db, Now: clock.now, ProviderOptions: opts})
						s.SetCluster(hub.Node(name))
						t.Cleanup(func() { s.SetCluster(nil); s.Close() })
						return s
					}
					a, b = node("a"), node("b")
				}
				claim := func(ctx context.Context, s *Service) (context.Context, AcquireRequest, func()) {
					req := acquireReq(true)
					if s == nil {
						return ctx, req, func() {}
					}
					ctx = context.WithValue(ctx, keepGuardKey{}, &keepGuard{db: s.db, provider: "account", hash: testHash})
					tid, drop, err := s.claimAdd(ctx, s.active()[0], testHash)
					if err != nil {
						t.Fatal(err)
					}
					req.TorrentID = tid
					return ctx, req, drop
				}
				keep, req, drop := claim(keep, a)
				if kind == config.DebridRealDebrid {
					req.Private = true
					var err error
					req, err = prepareAcquire(keep, provider, req, true)
					if err != nil {
						t.Fatal(err)
					}
				}
				_, err := acquire(keep, req)
				drop()
				if kind == config.DebridTorBox {
					if !limited.Load() || !errors.Is(err, ErrRateLimited) {
						t.Fatal("expected readiness throttle", err)
					}
					clock.add(31 * time.Second)
				} else {
					if !errors.Is(err, core.ErrPrivateUncached) {
						t.Fatal("expected private cache miss", err)
					}
					rd.mu.Lock()
					rd.selected = "1"
					rd.mu.Unlock()
				}
				if got := pace.answer(t.Context(), answerKey{hash: testHash}, clock.now()); got.torrentID != id {
					t.Errorf("lost acknowledged ID %q: %+v", id, got)
				}
				if remote {
					provider, pace = newAdapter()
				}
				play, req, release := claim(play, b)
				defer release()
				if remote && req.TorrentID != id {
					t.Errorf("lost cluster ID: %q", req.TorrentID)
				}
				got, err := acquire(play, req)
				if err != nil || got == nil || got.TorrentID != id || got.Added || posts.Load() != 1 {
					t.Fatalf("Play result %+v, err %v, POSTs %d", got, err, posts.Load())
				}
			})
		}
	}
}

// A terminal job must not outlive the provider's report, whether the
// report arrives with the add or on a later lookup of a retained ID.
func TestKeepTorrinTerminal(t *testing.T) {
	for _, tc := range []struct {
		name, initial, later string
		wantErr              error
	}{
		{"failed", "failed", "", ErrGone},
		{"evicted", "evicted", "", ErrGone},
		{"failed plan", "failed", "", ErrTooLarge},
		{"removed", "removed", "", ErrTransient},
		{"not found", "complete", "missing", ErrGone},
		{"later evicted", "complete", "evicted", ErrTransport},
		{"still valid", "complete", "complete", ErrTransport},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var posts, lookups atomic.Int32
			ready := func(w http.ResponseWriter, id string) {
				fmt.Fprintf(w, `{"id":%q,"status":"complete","stream_urls":[{"file_name":"Film.mkv","size":1500000000,"signed_url":"https://media.example/film"}]}`, id)
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "POST /api/jobs":
					w.WriteHeader(http.StatusAccepted)
					if posts.Add(1) > 1 {
						ready(w, "replacement")
						return
					}
					msg := ""
					if tc.wantErr == ErrTooLarge {
						msg = "plan size limit"
					}
					fmt.Fprintf(w, `{"id":"original","status":%q,"error":%q}`, tc.initial, msg)
				case "GET /api/jobs/original":
					n := lookups.Add(1)
					switch {
					case tc.later == "missing" || tc.later == "":
						http.NotFound(w, r)
					case n == 1:
						http.Error(w, "unavailable", http.StatusBadGateway)
					case tc.later == "evicted":
						fmt.Fprint(w, `{"id":"original","status":"evicted"}`)
					default:
						ready(w, "original")
					}
				case "GET /api/jobs/replacement":
					ready(w, "replacement")
				default:
					t.Error("unexpected request", r.Method, r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			db := store.OpenTest(t)
			cfg := config.Debrid{Providers: []config.DebridProvider{{ID: "account", Kind: config.DebridTorrin, Enabled: true, APIKey: torrinFixtureKey}}}
			s := NewService(cfg, Options{DB: db, ProviderOptions: fastOpts(srv.URL)})
			defer s.Close()
			s.SetCluster(clusterbus.NewHub().Node("one"))
			defer s.SetCluster(nil)
			e := s.active()[0]
			run := func(ctx context.Context) (Payload, error) {
				return s.acquireOn(ctx, e, Payload{InfoHash: testHash, Magnet: bareMagnet(testHash)}, acquireReq(false).Choose, true, false)
			}
			if _, err := run(core.WithKeepAdd(t.Context())); !errors.Is(err, tc.wantErr) {
				t.Fatal("Keep", err)
			}
			check := func(want string) {
				t.Helper()
				a := e.api.answer(t.Context(), answerKey{hash: testHash}, e.api.clock())
				var id, holder string
				if err := db.QueryRow(`SELECT torrent_id,claimed_by FROM debrid_torrents WHERE provider_id='account' AND info_hash=?`, testHash).Scan(&id, &holder); err != nil {
					t.Fatal(err)
				}
				e.api.mu.Lock()
				_, unresolved := e.api.keepSends[testHash]
				e.api.mu.Unlock()
				if a.torrentID != want || id != want || holder != "" || unresolved {
					t.Errorf("want %q, remembered %q, clustered %q, holder %q, unresolved %v", want, a.torrentID, id, holder, unresolved)
				}
			}
			if tc.wantErr == ErrTransport {
				check("original")
			} else {
				check("")
			}
			if tc.wantErr == ErrTooLarge {
				// The plan rejection still has its usual negative cache.
				return
			}
			wantID, wantPosts := "replacement", int32(2)
			if tc.later == "complete" {
				wantID, wantPosts = "original", 1
			}
			for range 2 {
				got, err := run(core.WithExplicitPlay(t.Context()))
				if err != nil || got.TorrentID != wantID {
					t.Fatal("Play", got.TorrentID, err)
				}
			}
			if posts.Load() != wantPosts {
				t.Errorf("got %d POSTs, want %d", posts.Load(), wantPosts)
			}
			if tc.later != "complete" && e.api.answer(t.Context(), answerKey{hash: testHash}, e.api.clock()).torrentID == "original" {
				t.Error("retained dead ID after replacement")
			}
		})
	}
}

func TestKeepTerminalReadiness(t *testing.T) {
	for _, tc := range []struct{ kind, status string }{
		{"torbox", "removed"}, {"realdebrid", "dead"}, {"offcloud", "error"},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			var posts atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost {
					posts.Add(1)
				}
				switch r.URL.Path {
				case "/torrents/createtorrent":
					fmt.Fprint(w, `{"success":true,"data":{"torrent_id":77}}`)
				case "/torrents/mylist":
					fmt.Fprintf(w, `{"success":true,"data":{"id":77,"download_state":%q}}`, tc.status)
				case "/torrents/addMagnet":
					w.WriteHeader(http.StatusCreated)
					fmt.Fprint(w, `{"id":"77"}`)
				case "/torrents/info/77":
					fmt.Fprintf(w, `{"id":"77","hash":%q,"status":%q}`, testHash, tc.status)
				case "/cloud":
					fmt.Fprintf(w, `{"requestId":"77","status":%q}`, tc.status)
				default:
					t.Error("unexpected endpoint", r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			cfg := config.Debrid{Providers: []config.DebridProvider{{ID: "account", Kind: tc.kind, Enabled: true, APIKey: testKey}}}
			s := NewService(cfg, Options{ProviderOptions: fastOpts(srv.URL)})
			defer s.Close()
			e := s.active()[0]
			ctx := core.WithKeepAdd(t.Context())
			req := acquireReq(false)
			req.RemoveUncached = false
			var err error
			if tc.kind == "realdebrid" {
				_, err = e.p.Acquire(ctx, req)
			} else {
				_, err = e.api.acquireRemembered(ctx, req, e.api.now, e.p.Acquire)
			}
			if err == nil || posts.Load() != 1 {
				t.Fatalf("expected a terminal result after one POST, got %v and %d POSTs", err, posts.Load())
			}
			if a := e.api.answer(t.Context(), answerKey{hash: testHash}, e.api.clock()); a.torrentID != "" || len(e.api.keepSends) != 0 {
				t.Fatalf("retained %q or unresolved send after %s", a.torrentID, tc.status)
			}
		})
	}
}
