package livetv

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/braedonsaunders/ether/internal/ramcache"
)

func TestTidyProviderEvidence(t *testing.T) {
	s := testService(t, Options{})
	ctx := t.Context()
	if _, err := s.ImportSource(ctx, Source{ID: "local", Name: "Local", Playlist: m3uFixture("a=HD Willow", "b=Family")}); err != nil {
		t.Fatal(err)
	}
	rows, err := s.Channels(ctx)
	if err != nil || len(rows) != 2 {
		t.Fatal(err)
	}
	a, b := rows[0], rows[1]
	if a.GuideID != "a" {
		a, b = b, a
	}
	applyGroupRule(t, s, tidyHome(t, s, a))
	if code := ownerJSON(t, s, "PATCH", "/channels/"+b.ID, `{"name":"HD Family"}`, &Channel{}); code != 200 {
		t.Fatal(code)
	}
	if _, err := s.Channels(ctx); err != nil {
		t.Fatal(err)
	}
	if c, err := s.DisplayChannel(ctx, a.ID); err != nil || c.Name != "HD Willow" {
		t.Fatal(c.Name, err)
	}
}

func TestTidyNewOverlap(t *testing.T) {
	s, a, _ := tidyPair(t, Options{})
	all := tidyRequest{Action: "clean", All: true, Exclude: []string{a.ID}}
	applyGroupRule(t, s, all)
	tidyHome(t, s, a)
	all.Exclude = nil
	if page := tidyCall(t, s, "preview", all, 200); page.Selected != 1 || page.Changed != 0 {
		t.Errorf("selected %d changed %d", page.Selected, page.Changed)
	}
	applyGroupRule(t, s, all)
	if c, err := s.DisplayChannel(t.Context(), a.ID); err != nil || c.Name != a.Name {
		t.Fatal(c.Name, err)
	}
	all.Include = []string{a.ID}
	applyGroupRule(t, s, all)
	if c, err := s.DisplayChannel(t.Context(), a.ID); err != nil || c.Name != "Willow" {
		t.Fatal(c.Name, err)
	}
}

func TestTidyKeepThroughOverlap(t *testing.T) {
	s, a, _ := tidyPair(t, Options{})
	applyGroupRule(t, s, tidyRequest{Action: "clean", All: true})
	applyGroupRule(t, s, tidyRequest{Action: "clean", ChannelIDs: []string{a.ID}, Restore: true})
	home := tidyHome(t, s, a)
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

func TestTidyConcurrentLogoImports(t *testing.T) {
	var hold atomic.Bool
	started, release := make(chan struct{}), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		version := 2
		if hold.Swap(false) {
			close(started)
			<-release
			version = 1
		}
		fmt.Fprintf(w, `[{"name":"Willow","url":"https://image.invalid/w%d"}]`, version)
	}))
	defer srv.Close()
	cache := ramcache.New()
	defer cache.Close()
	cache.SetBudget(8 << 20)
	s, a, _ := tidyPair(t, Options{ReviewCache: cache, LogoHTTP: srv.Client(), LogoIndexURL: func() string { return srv.URL }})
	applyGroupRule(t, s, tidyRequest{Action: "clean", All: true})
	ctx := t.Context()
	load := func(id string) error {
		_, err := s.ImportSource(ctx, Source{ID: id, Name: id, Playlist: m3uFixture("x=US| Oak HD")})
		return err
	}
	hold.Store(true)
	done := make(chan error, 1)
	go func() { done <- load("first") }()
	select {
	case <-started:
	case err := <-done:
		close(release)
		t.Fatal("missing request", err)
	}
	err := load("second")
	close(release)
	if other := <-done; err != nil || other != nil {
		t.Fatal(err, other)
	}
	const want = "https://image.invalid/w2"
	if got := s.reviewLogoIndex(ctx).exact("Willow"); got != want {
		t.Error("preview", got)
	}
	if c, err := s.DisplayChannel(ctx, a.ID); err != nil || c.Logo != want {
		t.Fatal(c.Logo, err)
	}
}
