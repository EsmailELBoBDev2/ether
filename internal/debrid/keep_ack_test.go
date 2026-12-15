package debrid

import (
	"context"
	"errors"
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
