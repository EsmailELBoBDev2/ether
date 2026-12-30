package resolver

import (
	"context"
	"crypto/sha1"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/debrid"
	"github.com/braedonsaunders/ether/internal/newznab"
	"github.com/braedonsaunders/ether/internal/store"
	"github.com/braedonsaunders/ether/internal/vault"
)

type payloadIndex struct {
	*fakeIndexer
	m *newznab.Manager
}

func (p payloadIndex) FetchNZB(ctx context.Context, r core.Release) ([]byte, error) {
	if r.ID == "live" {
		return []byte(strings.ReplaceAll(deadHereNZB, "movie", "another")), nil
	}
	return p.m.FetchNZB(ctx, r)
}

// The database and aliases survived a server move but the pack folder didn't.
func TestVaultMissingPayloadPlay(t *testing.T) {
	for _, mode := range []string{"auto", "exact", "resume", "session", "next-episode", "old-health", "old-dead", "back-online", "original-id", "search", "same-name", "search-error", "other-account", "budget", "refused", "fallback", "wrong-body", "background"} {
		t.Run(mode, func(t *testing.T) {
			req := core.ResolveRequest{Title: matrixTitle(), Client: webCaps()}
			ctx := core.WithFetchTitle(core.WithExplicitPlay(core.WithIndexerPurpose(t.Context(), core.IndexerPurposePlayback)), req.Title)
			db, dir := store.OpenTest(t), t.TempDir()
			lib, err := vault.Open(ctx, vault.Options{Dir: dir, DB: db})
			if err != nil {
				t.Fatal(err)
			}
			r := core.Release{ID: fmt.Sprintf("%x", sha1.Sum([]byte("ix|original"))), IndexerID: "ix", Indexer: "ix", GUID: "original",
				Name: "The.Signal.1999.1080p.WEB-DL.H264-GRP", TitleIDs: req.Title.IDs, Size: 8000 << 20}
			payload := deadHereNZB
			if mode == "next-episode" {
				r.Name = "The.Signal.S01.1080p.WEB-DL.H264-GRP"
				r.Info.FullSeason = true
				payload = strings.ReplaceAll(payload, "Movie.2020", "The.Signal.S01E01")
				second := strings.ReplaceAll(strings.ReplaceAll(payload, "S01E01", "S01E02"), "movie", "next")
				payload = strings.TrimSuffix(payload, "</nzb>") + strings.TrimPrefix(second, "<nzb>")
			}
			key, err := lib.Put(ctx, vault.PutRequest{Release: r, Source: r.IndexerID, NZB: []byte(payload)})
			if err != nil {
				t.Fatal(err)
			}
			var grabs, searches atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
				q := request.URL.Query()
				switch q.Get("t") {
				case "caps":
					fmt.Fprint(w, `<caps><searching><search available="yes" supportedParams="q"/></searching></caps>`)
				case "search":
					searches.Add(1)
					if mode == "search-error" {
						http.Error(w, "unavailable", http.StatusServiceUnavailable)
						return
					}
					guid := "original"
					if mode == "same-name" {
						guid = "unknown"
					}
					fmt.Fprintf(w, `<rss><channel><item><title>%s</title><guid>%s</guid></item></channel></rss>`, r.Name, guid)
				case "get":
					if q.Get("id") == "consume" {
						fmt.Fprint(w, strings.ReplaceAll(deadHereNZB, "movie", "first"))
						return
					}
					if grabs.Add(1) == 1 && mode == "back-online" {
						http.Error(w, "unavailable", http.StatusServiceUnavailable)
						return
					}
					if q.Get("id") != "original" {
						t.Errorf("wrong release %q", q.Get("id"))
					}
					switch mode {
					case "refused", "fallback":
						http.NotFound(w, request)
					case "wrong-body":
						fmt.Fprint(w, strings.ReplaceAll(deadHereNZB, "movie", "wrong"))
					default:
						fmt.Fprint(w, payload)
					}
				default:
					t.Errorf("unexpected indexer request %q", q.Get("t"))
				}
			}))
			t.Cleanup(server.Close)
			cfg := config.Indexer{ID: "ix", Name: "ix", URL: server.URL + "/api", Enabled: true, APIKey: "test"}
			if mode == "other-account" {
				cfg.ID = "different"
			} // same display name
			if mode == "budget" {
				cfg.DailyGrabs = 1
			}
			m := newznab.NewManager(db, []config.Indexer{cfg}, newznab.Options{Vault: lib})
			t.Cleanup(func() {
				m.Close() // drain the ordinary asynchronous vault writer
				switch mode {
				case "auto", "exact", "resume", "session", "next-episode", "old-health", "old-dead", "back-online", "original-id", "search":
					if _, err := lib.Get(context.Background(), key); err != nil {
						t.Errorf("file not restored: %v", err)
					}
					after, err := lib.Entry(context.Background(), key)
					if err != nil || after.Health == vault.HealthDead {
						t.Errorf("restored row still unusable: %v health=%v", err, after.Health)
					}
				case "wrong-body":
					if k, _, _ := lib.ByAlias(context.Background(), r.IndexerID, r.ID); k != key {
						t.Error("another copy replaced the original alias")
					}
				}
			})
			if mode == "budget" {
				first := r
				first.ID, first.GUID, first.Name = "consume", "consume", "Another.Title"
				if _, err := m.FetchNZB(ctx, first); err != nil {
					t.Fatal(err)
				}
			}
			p := core.QualityProfile{Name: "Library", MaxHeight: 1080, Language: "any"}
			idx := payloadIndex{&fakeIndexer{releases: []core.Release{rel("live", "The.Signal.1999.1080p.BluRay.x264.Proper-GRP", 8100)}}, m}
			if mode == "auto" {
				idx.releases = nil
			} else if mode == "old-dead" {
				idx.releases = []core.Release{r}
			}
			verifier := &toggleVerifier{}
			verifier.healthy.Store(true)
			s := New(idx, fakeHealth{}, nil, testCfg(), Options{Vault: lib, Verifier: verifier})
			defer s.Close()
			if mode != "search" && mode != "same-name" && mode != "search-error" && mode != "old-dead" {
				s.unionReleaseSet(req.Title.Key, []core.Release{r})
			}
			if mode != "original-id" {
				if _, err = db.ExecContext(ctx, "UPDATE vault_releases SET cache_id='' WHERE key=?", key); err != nil {
					t.Fatal(err)
				}
			}
			if mode != "old-health" {
				if err = lib.MarkHealth(ctx, key, vault.HealthOK); err != nil {
					t.Fatal(err)
				}
			}
			if err := lib.(vault.Chooser).MarkChosen(ctx, key, ProfileFingerprint(p, wantedAudio(p, req.User, s.catalogLanguage()))); err != nil {
				t.Fatal(err)
			}
			if err = os.RemoveAll(filepath.Join(dir, "packs")); err != nil {
				t.Fatal(err)
			}
			if err = os.MkdirAll(filepath.Join(dir, "packs"), 0700); err != nil {
				t.Fatal(err)
			}
			if _, err = lib.Get(ctx, key); !errors.Is(err, vault.ErrPayloadMissing) {
				t.Fatalf("expected missing payload, got %v", err)
			}
			e, err := lib.Entry(ctx, key)
			if err != nil {
				t.Fatal(err)
			}
			v := vault.ReleaseFor(e)
			health := func() vault.Health {
				after, err := lib.Entry(ctx, key)
				if err != nil {
					t.Fatal(err)
				}
				return after.Health
			}
			switch mode {
			case "background":
				speculative, _ := core.WithSpeculative(ctx)
				for _, bg := range []context.Context{t.Context(), speculative, core.WithLocalResponse(ctx), core.WithPlaybackProbe(ctx)} {
					_, err := s.FetchPlaybackNZB(bg, v, m.FetchNZB)
					if !errors.Is(err, vault.ErrPayloadMissing) || health() != vault.HealthOK || grabs.Load()+searches.Load() != 0 {
						t.Fatalf("background repair: %v, grabs=%d searches=%d", err, grabs.Load(), searches.Load())
					}
				}
				return
			case "old-dead":
				if err := lib.MarkHealth(ctx, key, vault.HealthDead); err != nil {
					t.Fatal(err)
				}
				res, err := s.resolve(ctx, req, p, config.Quality{}, profileDecision{})
				if err != nil || res.Release.ID != r.ID || idx.searches.Load() != 1 {
					t.Fatalf("ordinary Play: %v searches=%d", err, idx.searches.Load())
				}
			case "back-online", "budget", "other-account", "search-error":
				req.Prefer, req.PreferredOnly = v.ID, true
				_, err := s.resolve(ctx, req, p, config.Quality{}, profileDecision{})
				if err == nil || health() != vault.HealthOK {
					t.Fatalf("temporary failure: %v health=%v", err, health())
				}
				if mode == "budget" && !errors.Is(err, core.ErrBudgetExhausted) {
					t.Fatalf("budget: %v", err)
				}
				if mode == "back-online" {
					res, err := s.resolve(ctx, req, p, config.Quality{}, profileDecision{})
					if err != nil || res.Release.ID != v.ID || string(res.NZB) != payload {
						t.Fatalf("next press: %v", err)
					}
				}
			case "next-episode":
				v.Info.FullSeason = true
				v.Target = &core.ReleaseTarget{Season: 1, Episode: 2, PackID: v.ID}
				v.ID = "second"
				body, err := s.FetchPlaybackNZB(ctx, v, debrid.NewIndexer(m, nil).FetchNZB)
				if err != nil || !strings.Contains(string(body), "next1@x") || strings.Contains(string(body), "movie1@x") {
					t.Fatalf("next episode: %v, %q", err, body)
				}
			case "session":
				body, err := s.FetchPlaybackNZB(ctx, v, m.FetchNZB)
				if err != nil || string(body) != deadHereNZB {
					t.Fatalf("session: %v, %q", err, body)
				}
			default:
				if mode != "auto" {
					req.Prefer = v.ID
					req.PreferredOnly = mode != "resume" && mode != "fallback"
				}
				res, err := s.resolve(ctx, req, p, config.Quality{}, profileDecision{})
				if mode == "refused" || mode == "same-name" || mode == "wrong-body" {
					if err == nil || !core.VersionGivesWay(err) || health() != vault.HealthDead {
						t.Fatalf("failed pick: %v, health=%v", err, health())
					}
					for range 10 {
						if _, err = s.FetchPlaybackNZB(ctx, v, m.FetchNZB); err == nil {
							t.Fatal("dead copy played")
						}
					}
				} else if mode == "fallback" {
					if err != nil || res.Release.ID != "live" || health() != vault.HealthDead {
						t.Fatalf("fallback: %v, health=%v, grabs=%d", err, health(), grabs.Load())
					}
				} else if err != nil || res.Release.ID != v.ID || mode != "auto" && idx.searches.Load() != 0 {
					t.Fatalf("replay: %v, searches=%d, grabs=%d", err, idx.searches.Load(), grabs.Load())
				}
			}
			wantSearch, wantGrab := int32(0), int32(1)
			if mode == "search" || mode == "same-name" || mode == "search-error" {
				wantSearch = 1
			}
			if mode == "back-online" {
				wantGrab = 2
			}
			if mode == "same-name" || mode == "other-account" || mode == "budget" || mode == "search-error" {
				wantGrab = 0
			}
			if searches.Load() != wantSearch || grabs.Load() != wantGrab {
				t.Fatalf("searches=%d grabs=%d, want %d and %d", searches.Load(), grabs.Load(), wantSearch, wantGrab)
			}
		})
	}
}
