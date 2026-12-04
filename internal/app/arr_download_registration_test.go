package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/braedonsaunders/ether/internal/arrdownload"
	"github.com/braedonsaunders/ether/internal/collections"
	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/store"
)

func TestArrDownloadRegistration(t *testing.T) {
	for _, kind := range []string{"radarr", "sonarr"} {
		t.Run(kind, func(t *testing.T) {
			ctx := context.Background()
			db := store.OpenTest(t)
			a := &App{db: db, arrDownloads: &arrdownload.Service{DB: db}}
			var mu sync.Mutex
			clients := []collections.ArrDownloadClient{{ID: 1, Name: "Owner qBittorrent", Implementation: "QBittorrent"}}
			var writes, tests int
			const api = "/arr/api/v3/downloadclient"
			fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				if r.Header.Get("X-Api-Key") != "owner-arr-key" {
					t.Error("missing Arr API key")
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				if r.Method == http.MethodGet && r.URL.Path == api {
					_ = json.NewEncoder(w).Encode(clients)
					return
				}
				if r.Method == http.MethodDelete {
					writes++
					id, _ := strconv.Atoi(strings.TrimPrefix(r.URL.Path, api+"/"))
					for i, c := range clients {
						if c.ID == id {
							clients = append(clients[:i], clients[i+1:]...)
							break
						}
					}
					w.WriteHeader(http.StatusNoContent)
					return
				}
				var want collections.ArrDownloadClient
				if err := json.NewDecoder(r.Body).Decode(&want); err != nil {
					t.Error(err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				settings := map[string]any{}
				for _, field := range want.Fields {
					settings[field.Name] = field.Value
				}
				category := "movieCategory"
				if kind == "sonarr" {
					category = "tvCategory"
				}
				if settings[category] != "ether" || want.Priority != 1 || settings["host"] != "ether" {
					t.Errorf("unexpected client: %+v", want)
				}
				if r.URL.Path == api+"/test" && r.Method == http.MethodPost {
					tests++
					w.WriteHeader(http.StatusOK)
					return
				}
				writes++
				if r.Method == http.MethodPost && r.URL.Path == api {
					want.ID = len(clients) + 1
					clients = append(clients, want)
				} else if r.Method == http.MethodPut {
					for i, c := range clients {
						if c.ID == want.ID {
							clients[i] = want
						}
					}
				} else {
					t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				_ = json.NewEncoder(w).Encode(want)
			}))
			defer fake.Close()

			row := config.ArrIntegration{ID: "home", Kind: kind, URL: fake.URL + "/arr", Name: "Home", APIKey: "owner-arr-key",
				DownloadClient: config.ArrDownloadClient{EtherURL: "http://ether:32450", CompletedPath: t.TempDir()},
			}
			syncClient := func() {
				t.Helper()
				if err := a.syncArrDownloadClient(ctx, row, true, false); err != nil {
					t.Fatal(err)
				}
			}
			syncClient()
			mu.Lock()
			if writes != 0 || tests != 0 {
				t.Error("a read-only connection wrote to the arr")
			}
			mu.Unlock()
			row.Mode = "full"
			syncClient()
			if !a.arrDownloads.Status(ctx, row.ID).Registered {
				t.Fatal("Ether did not record successful registration")
			}
			mu.Lock()
			if len(clients) != 3 || writes != 2 || tests != 2 {
				t.Errorf("registration: %d clients, %d writes, %d tests", len(clients), writes, tests)
			} else {
				clients[1].Name = "Renamed Ether client"
			}
			mu.Unlock()
			row.Mode = "readonly"
			syncClient()
			mu.Lock()
			if len(clients) != 1 || clients[0].ID != 1 || writes != 4 {
				t.Errorf("unregister changed the wrong clients: %+v", clients)
			}
			mu.Unlock()
		})
	}
}
