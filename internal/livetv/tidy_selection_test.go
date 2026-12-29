package livetv

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/braedonsaunders/ether/internal/ramcache"
)

func TestTidyMajoritySelection(t *testing.T) {
	s := testService(t, Options{})
	var playlist strings.Builder
	playlist.WriteString("#EXTM3U\n")
	for i := 1; i <= 401; i++ {
		prefix := ""
		if i <= 200 || i == 401 {
			prefix = "HD "
		}
		fmt.Fprintf(&playlist, "#EXTINF:-1 tvg-id=\"%d\",%sStation %d\nhttps://owner.invalid/%d\n", i, prefix, i, i)
	}
	if _, err := s.ImportSource(t.Context(), Source{ID: "local", Name: "Local", Playlist: playlist.String()}); err != nil {
		t.Fatal(err)
	}
	req := tidyRequest{Action: "clean", All: true, Limit: 100}
	page := tidyCall(t, s, "preview", req, 200)
	req.Revision = page.Revision
	req.Offset = 400
	last := tidyCall(t, s, "preview", req, 200)
	req.PreviousExclude = &[]string{}
	req.Exclude = []string{last.Rows[0].ID}
	got := tidyCall(t, s, "preview", req, 200)
	if len(got.Revised) != 0 {
		t.Fatalf("one exclusion revised %d sibling names", len(got.Revised))
	}
}

func TestTidyExplicitRecheck(t *testing.T) {
	s, a, _ := tidyPair(t, Options{})
	req := tidyRequest{Action: "clean", All: true, Exclude: []string{a.ID}}
	applyGroupRule(t, s, req)
	req.Exclude = nil
	page := tidyCall(t, s, "preview", req, 200)
	if page.Selected != 1 {
		t.Errorf("selected %d", page.Selected)
	}
	body := fmt.Sprintf(`{"action":"clean","all":true,"revision":%q,"include":[%q],"previousExclude":[]}`, page.Revision, a.ID)
	var got tidyResult
	if code := ownerJSON(t, s, "POST", "/tidy/preview", body, &got); code != 200 || got.Changed != 1 {
		t.Fatal(code, got)
	}
	data, _ := json.Marshal(map[string]any{"action": "clean", "all": true, "revision": got.Revision, "include": []string{a.ID}})
	if code := ownerJSON(t, s, "POST", "/tidy/apply", string(data), &got); code != 200 || got.Changed != 1 {
		t.Fatal(code, got)
	}
	if c, err := s.DisplayChannel(t.Context(), a.ID); err != nil || c.Name != "Willow" {
		t.Fatal(c.Name, err)
	}
}

func TestTidyImportReviewOrder(t *testing.T) {
	var version atomic.Int64
	version.Store(1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `[{"name":"Willow","url":"https://image.invalid/w%d"}]`, version.Load())
	}))
	defer srv.Close()
	cache := ramcache.New()
	defer cache.Close()
	cache.SetBudget(8 << 20)
	var url atomic.Value
	url.Store(srv.URL + "/one")
	s, a, _ := tidyPair(t, Options{ReviewCache: cache, LogoHTTP: srv.Client(), LogoIndexURL: func() string { return url.Load().(string) }})
	req := tidyRequest{Action: "clean", All: true}
	req.Revision = tidyCall(t, s, "preview", req, 200).Revision
	late := s.readLogoIndex(t.Context())
	version.Store(2)
	load := func() {
		if _, err := s.ImportSource(t.Context(), Source{ID: "local", Name: "Local", Playlist: m3uFixture("a=UK| Willow HD", "b=US| Bay HD")}); err != nil {
			t.Fatal(err)
		}
	}
	load()
	if _, err := s.tidyChannels(t.Context(), req, true); err != ErrChannelChanged {
		t.Errorf("stale first preview accepted %v", err)
	}
	req.Revision = ""
	applyGroupRule(t, s, req)
	url.Store(srv.URL + "/two")
	load()
	s.installTidyArt(late)
	if idx := s.tidyArt.Load(); idx == nil || idx.config == late.config {
		t.Error("installed stale index")
	}
	if c, err := s.DisplayChannel(t.Context(), a.ID); err != nil || c.Logo != "https://image.invalid/w2" {
		t.Errorf("late index %q %v", c.Logo, err)
	}
}

func TestTidyRevisedPages(t *testing.T) {
	s := testService(t, Options{})
	if _, err := s.ImportSource(t.Context(), Source{ID: "local", Name: "Local", Playlist: m3uFixture("a=US| Bay HD", "b=UK| Sky HD", "c=US| Valley HD", "d=UK| Oak HD")}); err != nil {
		t.Fatal(err)
	}
	req := tidyRequest{Action: "clean", All: true, Limit: 1}
	req.Revision = tidyCall(t, s, "preview", req, 200).Revision
	cs, err := s.Channels(t.Context())
	if err != nil || len(cs) != 4 {
		t.Fatal(err)
	}
	for _, c := range cs {
		req.Exclude = append(req.Exclude, c.ID)
	}
	req.PreviousExclude = &[]string{}
	seen := map[string]bool{}
	revision := ""
	for i := 0; i < 3; i++ {
		req.RevisedOffset = i
		page := tidyCall(t, s, "preview", req, 200)
		if page.RevisedTotal != 3 || len(page.Revised) != 1 || seen[page.Revised[0].ID] || i > 0 && revision != page.Revision {
			t.Fatal(page)
		}
		seen[page.Revised[0].ID] = true
		revision = page.Revision
	}
}

func TestTidyRecheckScope(t *testing.T) {
	s, a, _ := tidyPair(t, Options{})
	home := tidyHome(t, s, a)
	applyGroupRule(t, s, tidyRequest{Action: "clean", All: true, Exclude: []string{a.ID}})
	home.Include = []string{a.ID}
	applyGroupRule(t, s, home)
	if c, err := s.DisplayChannel(t.Context(), a.ID); err != nil || c.Name != "Willow" {
		t.Fatal(c.Name, err)
	}
	home.Include = nil
	home.Restore = true
	applyGroupRule(t, s, home)
	if c, err := s.DisplayChannel(t.Context(), a.ID); err != nil || c.Name != a.Name || !tidyFlags(c).KeepOriginal {
		t.Fatal(c.Name, err)
	}
}
