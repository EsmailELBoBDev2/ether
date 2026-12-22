package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/mediux"
	"github.com/braedonsaunders/ether/internal/plextv"
)

type mediuxGalleryTransport struct {
	mu    sync.Mutex
	paths []string
}

func (f *mediuxGalleryTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	f.mu.Lock()
	f.paths = append(f.paths, r.URL.Host+r.URL.Path)
	f.mu.Unlock()
	const header = `"id":112,"title":"Gallery show","creator":{"username":"artist"}`
	var body io.Reader
	contentType := "application/json"
	switch r.URL.Host + r.URL.Path {
	case mediux.APIHost + "/shows/440/sets":
		body = strings.NewReader(`{"data":[{` + header + `}]}`)
	case mediux.APIHost + "/show-set/112":
		body = strings.NewReader(`{"data":{"kind":"showSet",` + header + `,"show":{"id":440,"title":"Gallery show",
			"poster":{"id":"cdb3f291-256a-4d31-8c4d-ca31ec050001","extension":"jpg"},
			"seasons":[{"seasonNumber":0,"poster":{"id":"cdb3f291-256a-4d31-8c4d-ca31ec050002","extension":"jpg"},
				"episodes":[{"episodeNumber":1,"titlecard":{"id":"cdb3f291-256a-4d31-8c4d-ca31ec050003","extension":"jpg"}}]}]}}}`)
	case mediux.ImageHost + "/assets/w300/cdb3f291-256a-4d31-8c4d-ca31ec050001.avif",
		mediux.ImageHost + "/assets/w300/cdb3f291-256a-4d31-8c4d-ca31ec050002.avif",
		mediux.ImageHost + "/assets/w300/cdb3f291-256a-4d31-8c4d-ca31ec050003.avif":
		body, contentType = bytes.NewReader(routeSweepMediUXPoster), "image/avif"
	default:
		return nil, fmt.Errorf("unexpected gallery request %s", r.URL)
	}
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {contentType}}, Body: io.NopCloser(body)}, nil
}

func TestMediUXGalleryLoadsVisibleKindWithoutPreview(t *testing.T) {
	f := &mediuxGalleryTransport{}
	a := setupTestAppConfigured(t, true, Options{fixtureMediUXTransport: f}, func(cfg *config.Config) {
		cfg.Catalog.TMDBDisabled = true
	})
	ctx := t.Context()
	if err := a.users.SetOwner(ctx, plextv.Account{ID: 42, Username: "owner"}, "test-owner"); err != nil {
		t.Fatal(err)
	}
	key := core.ShowKey(440)
	if err := a.catalog.UpsertTitle(ctx, core.Title{Key: key, Type: core.TypeShow, Title: "Gallery show", IDs: core.IDs{TMDB: 440}}, true); err != nil {
		t.Fatal(err)
	}
	request := func(path string, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, path, nil).WithContext(ctx)
		r.RemoteAddr = "127.0.0.1:1000"
		r.Header.Set("X-Ether-Admin-Token", "test-owner")
		w := httptest.NewRecorder()
		a.Handler().ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s returned %d, want %d: %s", path, w.Code, want, w.Body)
		}
		return w
	}
	assertCalls := func(want ...string) {
		t.Helper()
		f.mu.Lock()
		defer f.mu.Unlock()
		if strings.Join(f.paths, "\n") != strings.Join(want, "\n") {
			t.Fatalf("upstream requests = %v, want %v", f.paths, want)
		}
		f.paths = nil
	}
	var list struct{ Sets []mediuxSetCard }
	raw := request(mediuxAdminBase+"/sets?targetKey="+key.String(), http.StatusOK)
	if err := json.Unmarshal(raw.Body.Bytes(), &list); err != nil || len(list.Sets) != 1 || len(list.Sets[0].Thumbs) != 4 {
		t.Fatalf("gallery list = %s (%v)", raw.Body, err)
	}
	assertCalls(mediux.APIHost + "/shows/440/sets")
	paths := make(map[string]string)
	for _, thumb := range list.Sets[0].Thumbs {
		paths[thumb["kind"]] = thumb["imageUrl"]
	}
	const set = mediux.APIHost + "/show-set/112"
	for i, kind := range []string{"poster", "season_poster", "title_card"} {
		img := request(paths[kind], http.StatusOK)
		if img.Header().Get("Content-Type") != "image/avif" || !bytes.Equal(img.Body.Bytes(), routeSweepMediUXPoster) {
			t.Fatalf("%s was not the AVIF rendition", kind)
		}
		assertCalls(set, fmt.Sprintf("%s/assets/w300/cdb3f291-256a-4d31-8c4d-ca31ec05000%d.avif", mediux.ImageHost, i+1))
	}
	request(paths["backdrop"], http.StatusNotFound)
	assertCalls(set)
	request(mediuxAdminBase+"/thumbnails/show/112?kind=invalid", http.StatusBadRequest)
	assertCalls()
	var previews int
	if err := a.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM artwork_mediux_preview").Scan(&previews); err != nil || previews != 0 {
		t.Fatalf("gallery allocated %d previews, %v", previews, err)
	}
}
