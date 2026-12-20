package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/braedonsaunders/ether/internal/blobcache"
	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/plextv"
)

func TestCacheSnapshotExplainsReleasesAndOwnerPin(t *testing.T) {
	a := setupTestApp(t, true)
	if err := a.users.SetOwner(context.Background(), plextv.Account{ID: 42, Username: "owner"}, "test-owner"); err != nil {
		t.Fatal(err)
	}
	if err := a.cache.Put("release", 0, []byte("cached")); err != nil {
		t.Fatal(err)
	}
	a.cache.RecordProvenance(core.CacheProvenance{ReleaseID: "release", File: "Film.mkv", Source: "Release.Name", Title: "Film", Size: 100, Cause: core.CacheCausePlaying})

	call := func(method, path, body, csrf string) *httptest.ResponseRecorder {
		var reader *strings.Reader
		if body == "" {
			reader = strings.NewReader("")
		} else {
			reader = strings.NewReader(body)
		}
		r := httptest.NewRequest(method, "http://localhost"+path, reader)
		r.RemoteAddr = "127.0.0.1:1000"
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Plex-Token", "test-owner")
		if csrf != "" {
			r.Header.Set("X-Ether-Request", csrf)
		}
		w := httptest.NewRecorder()
		a.handler.ServeHTTP(w, r)
		return w
	}
	if w := call("POST", "/ether/api/cache/pin", `{"releaseId":"release","pinned":true}`, "1"); w.Code != 204 {
		t.Fatalf("pin %d %s", w.Code, w.Body)
	}
	w := call("GET", "/ether/api/cache/", "", "")
	if w.Code == http.StatusAccepted {
		a.cacheSnapshots.mu.Lock()
		done := a.cacheSnapshots.summary.refreshDone
		a.cacheSnapshots.mu.Unlock()
		// A nil channel means the refresh is no longer running.
		if done != nil {
			select {
			case <-done:
			case <-t.Context().Done():
				t.Fatal(t.Context().Err())
			}
		}
		w = call("GET", "/ether/api/cache/", "", "")
	}
	if w.Code != 200 {
		t.Fatalf("snapshot %d %s", w.Code, w.Body)
	}
	var snapshot struct {
		Releases []struct {
			ReleaseID string `json:"ReleaseID"`
			Reason    *struct {
				Causes    []core.CacheCause `json:"causes"`
				Retention struct {
					Kind string   `json:"kind"`
					Pins []string `json:"pins"`
				} `json:"retention"`
				File   string `json:"file"`
				Source string `json:"source"`
			} `json:"reason"`
		} `json:"releases"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &snapshot); err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, r := range snapshot.Releases {
		if r.ReleaseID != "release" {
			continue
		}
		found = true
		if r.Reason == nil || r.Reason.File != "Film.mkv" || r.Reason.Source != "Release.Name" {
			t.Fatalf("reason = %+v", r.Reason)
		}
		codes := map[string]bool{}
		for _, c := range r.Reason.Causes {
			codes[c.Code] = true
		}
		if !codes[core.CacheCausePlayed] || !codes[core.CacheCauseOwnerPin] || codes[core.CacheCausePlaying] || codes[core.CacheCausePaused] {
			t.Fatalf("causes = %+v", r.Reason.Causes)
		}
		if r.Reason.Retention.Kind != "pinned" || len(r.Reason.Retention.Pins) == 0 {
			t.Fatalf("retention = %+v", r.Reason.Retention)
		}
	}
	if !found {
		t.Fatal("release missing from snapshot")
	}
	for _, key := range []string{`"Username"`, `"UserID"`, `"username"`, `"userId"`, `"accountId"`} {
		if strings.Contains(w.Body.String(), key) {
			t.Fatalf("snapshot exposes %s", key)
		}
	}
}

func TestCacheSnapshotPollsWhileVolumeIsBlocked(t *testing.T) {
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) {
			var pgURL string
			if backend == "postgres" {
				pgURL = clusterSchemaURL(t)
			}
			a := setupTestAppConfigured(t, true, Options{}, func(c *config.Config) {
				if pgURL != "" {
					c.Database = config.Database{Driver: config.DatabasePostgres, URL: pgURL}
				}
			})
			started := make(chan struct{})
			unblock := make(chan struct{})
			release := sync.OnceFunc(func() { close(unblock) })
			var checkOnce sync.Once
			var blockVolume bool
			files, err := blobcache.Open(t.TempDir(), blobcache.Options{
				Unified: true, SweepPeriod: -1,
				CheckVolume: func() error {
					if blockVolume {
						checkOnce.Do(func() {
							close(started)
							<-unblock
						})
					}
					return nil
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			blockVolume = true
			original := a.mediaFiles
			a.mediaFiles = files
			t.Cleanup(func() {
				release()
				a.Close()
				_ = files.Close()
				a.mediaFiles = original
			})
			poll := func() *httptest.ResponseRecorder {
				w := httptest.NewRecorder()
				a.serveCacheSnapshot(w, httptest.NewRequest(http.MethodGet, "/", nil), false)
				return w
			}
			if w := poll(); w.Code != http.StatusAccepted {
				t.Fatalf("cold poll: %d %s", w.Code, w.Body)
			}
			<-started
			a.cacheSnapshots.mu.Lock()
			done := a.cacheSnapshots.summary.refreshDone
			a.cacheSnapshots.mu.Unlock()
			for range 3 {
				if w := poll(); w.Code != http.StatusAccepted {
					t.Fatalf("poll during volume check: %d %s", w.Code, w.Body)
				}
			}
			release()
			<-done
			ready := poll()
			if ready.Code != http.StatusOK {
				t.Fatalf("ready poll: %d %s", ready.Code, ready.Body)
			}
			a.invalidateCacheSnapshots()
			if w := poll(); w.Code != http.StatusOK || w.Body.String() != ready.Body.String() {
				t.Fatalf("poll after invalidation: %d %s", w.Code, w.Body)
			}
		})
	}
}
