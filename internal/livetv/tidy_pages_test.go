package livetv

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/braedonsaunders/ether/internal/ramcache"
)

func TestTidyCheckboxSibling(t *testing.T) {
	s, a, b := tidyPair(t, Options{})
	ctx := t.Context()
	rows, err := s.Channels(ctx)
	if err != nil || rows[0].ID != a.ID {
		t.Fatal(err)
	}
	if _, err = s.ImportSource(ctx, Source{ID: "local", Name: "Local", Playlist: m3uFixture("a=UK| Willow HD", "b=US| Bay HD", "c=US| Oak HD")}); err != nil {
		t.Fatal(err)
	}
	req := tidyHome(t, s, a, b)
	req.Limit = 1
	page := tidyCall(t, s, "preview", req, 200)
	if page.Rows[0].NextName != "Willow" {
		t.Fatal(page)
	}
	req.Revision = page.Revision
	req.Offset = 1
	tidyCall(t, s, "preview", req, 200)
	rows, err = s.Channels(ctx)
	if err != nil || len(rows) != 3 {
		t.Fatal(err)
	}
	for _, c := range rows {
		if c.GuideID == "c" {
			if code := ownerJSON(t, s, "PATCH", "/channels/"+c.ID, `{"name":"Willow"}`, &Channel{}); code != 200 {
				t.Fatal(code)
			}
		}
	}
	tidyCall(t, s, "preview", req, 409)
	req.Exclude = []string{b.ID}
	req.PreviousExclude = &[]string{}
	tidyCall(t, s, "preview", req, 409)
}

func TestTidyOffPageChange(t *testing.T) {
	s := testService(t, Options{})
	if _, err := s.ImportSource(t.Context(), Source{ID: "local", Name: "Local", Playlist: m3uFixture("a=UK| Willow HD", "b=US| Willow HD")}); err != nil {
		t.Fatal(err)
	}
	req := tidyRequest{Action: "clean", All: true, Limit: 1}
	first := tidyCall(t, s, "preview", req, 200)
	req.Offset, req.Revision = 1, first.Revision
	second := tidyCall(t, s, "preview", req, 200)
	req.Exclude = []string{second.Rows[0].ID}
	req.PreviousExclude = &[]string{}
	body, _ := json.Marshal(req)
	var got struct {
		Rows, Revised []tidyRow
		Revision      string
	}
	if code := ownerJSON(t, s, "POST", "/tidy/preview", string(body), &got); code != 200 || len(got.Rows) != 1 || got.Rows[0].ID != second.Rows[0].ID || len(got.Revised) != 1 || got.Revised[0].ID != first.Rows[0].ID || got.Revised[0].NextName != "Willow" {
		t.Fatal(code, got)
	}
	req.PreviousExclude = nil
	req.Revision = got.Revision
	if applied := tidyCall(t, s, "apply", req, 200); applied.Changed != 1 {
		t.Fatal(applied)
	}
	if c, err := s.DisplayChannel(t.Context(), first.Rows[0].ID); err != nil || c.Name != "Willow" {
		t.Fatal(c.Name, err)
	}

}

func TestTidyRepeatedSelection(t *testing.T) {
	s, a, _ := tidyPair(t, Options{})
	req := tidyRequest{Action: "clean", All: true, Exclude: []string{a.ID}}
	var initial string
	for i := 0; i < 6; i++ {
		applyGroupRule(t, s, req)
		var data string
		if err := s.o.DB.QueryRowContext(t.Context(), "SELECT data FROM livetv_cleanup_rules WHERE id=1").Scan(&data); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			initial = data
		} else if initial != data {
			t.Fatalf("rule grew %d -> %d", len(initial), len(data))
		}
	}
}

func TestTidyPageArt(t *testing.T) {
	var version atomic.Int64
	version.Store(1)
	var offline atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if offline.Load() {
			http.Error(w, "offline", 503)
			return
		}
		fmt.Fprintf(w, `[{"name":"Willow","url":"https://image.invalid/w%d"}]`, version.Load())
	}))
	defer srv.Close()
	var url atomic.Value
	url.Store(srv.URL + "/one")
	cache := ramcache.New()
	defer cache.Close()
	cache.SetBudget(8 << 20)
	s, a, _ := tidyPair(t, Options{ReviewCache: cache, LogoHTTP: srv.Client(), LogoIndexURL: func() string { return url.Load().(string) }})
	tidyHome(t, s, a)
	req := tidyRequest{Action: "clean", All: true, Limit: 1}
	req.Revision = tidyCall(t, s, "preview", req, 200).Revision
	req.Offset = 1
	page := tidyCall(t, s, "preview", req, 200)
	req.Exclude = []string{page.Rows[0].ID}
	req.PreviousExclude = &[]string{}
	version.Store(2)
	cache.SetBudget(0)
	if _, err := s.tidyChannels(t.Context(), req, false); err != ErrChannelChanged {
		t.Error("logo drift", err)
	}
	cache.SetBudget(8 << 20)
	version.Store(1)
	applyGroupRule(t, s, tidyRequest{Action: "clean", All: true})
	version.Store(2)
	load := func() {
		if _, err := s.ImportSource(t.Context(), Source{ID: "local", Name: "Local", Playlist: m3uFixture("a=UK| Willow HD", "b=US| Bay HD")}); err != nil {
			t.Fatal(err)
		}
	}
	check := func(where string) {
		t.Helper()
		if c, err := s.DisplayChannel(t.Context(), a.ID); err != nil || c.Logo != "https://image.invalid/w2" {
			t.Errorf("%s logo=%q %v", where, c.Logo, err)
		}
	}
	load()
	check("import")
	group := tidyRequest{Action: "clean", Restore: true, Groups: []tidyGroup{{SourceID: "local"}}}
	applyGroupRule(t, s, group)
	check("restore")
	load()
	url.Store(srv.URL + "/two")
	load()
	offline.Store(true)
	cache.SetBudget(0)
	group.Restore = false
	applyGroupRule(t, s, group)
	check("new URL offline")
}
