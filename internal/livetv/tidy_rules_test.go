package livetv

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/braedonsaunders/ether/internal/ramcache"
)

func tidyPair(t *testing.T, o Options) (*Service, Channel, Channel) {
	t.Helper()
	s := testService(t, o)
	if _, err := s.ImportSource(t.Context(), Source{ID: "local", Name: "Local", Playlist: m3uFixture("a=UK| Willow HD", "b=US| Bay HD")}); err != nil {
		t.Fatal(err)
	}
	rows, err := s.Channels(t.Context())
	if err != nil || len(rows) != 2 {
		t.Fatal(rows, err)
	}
	if rows[0].GuideID != "a" {
		rows[0], rows[1] = rows[1], rows[0]
	}
	return s, rows[0], rows[1]
}
func tidyHome(t *testing.T, s *Service, cs ...Channel) tidyRequest {
	t.Helper()
	g := OwnerGroup{ID: "home", Name: "Home"}
	for _, c := range cs {
		g.Channels = append(g.Channels, c.ID)
	}
	if err := s.SaveOwnerGroups(t.Context(), []OwnerGroup{g}); err != nil {
		t.Fatal(err)
	}
	return tidyRequest{Action: "clean", Groups: []tidyGroup{{OwnerGroupID: g.ID}}}
}
func TestTidyRestoreAllBindsRules(t *testing.T) {
	s, a, b := tidyPair(t, Options{})
	all := tidyRequest{Action: "clean", All: true}
	applyGroupRule(t, s, all)
	all.Restore = true
	all.Revision = tidyCall(t, s, "preview", all, 200).Revision
	applyGroupRule(t, s, tidyHome(t, s, a, b))
	tidyCall(t, s, "apply", all, 409)
	if p, err := readTidyPolicy(t.Context(), s.o.DB); err != nil || len(p.Clean.Groups) != 2 {
		t.Fatal(p, err)
	}
}
func TestTidyExcludeExistingGroup(t *testing.T) {
	s, a, b := tidyPair(t, Options{})
	home := tidyHome(t, s, b)
	applyGroupRule(t, s, home)
	applyGroupRule(t, s, tidyRequest{Action: "clean", All: true, Exclude: []string{a.ID, b.ID}})
	tidyHome(t, s, a, b)
	if got, err := s.DisplayChannel(t.Context(), a.ID); err != nil || got.Name != a.Name || !tidyFlags(got).KeepOriginal {
		t.Errorf("excluded later member %q %v", got.Name, err)
	}
	if got, err := s.DisplayChannel(t.Context(), b.ID); err != nil || got.Name != "Bay" {
		t.Errorf("existing member %q %v", got.Name, err)
	}
}
func TestTidyDormantException(t *testing.T) {
	s, a, b := tidyPair(t, Options{})
	req := tidyHome(t, s, a, b)
	req.Exclude = []string{a.ID}
	applyGroupRule(t, s, req)
	tidyHome(t, s, b)
	if got, err := s.DisplayChannel(t.Context(), a.ID); err != nil || tidyFlags(got).KeepOriginal {
		t.Errorf("off-group action %v %v", got.Tidy, err)
	}
	if _, err := s.tidyChannels(t.Context(), tidyRequest{Action: "clean", ChannelIDs: []string{a.ID}}, false); err == nil {
		t.Error("off-group edit accepted")
	}
	tidyHome(t, s, a, b)
	if got, err := s.DisplayChannel(t.Context(), a.ID); err != nil || got.Name != a.Name || !tidyFlags(got).KeepOriginal {
		t.Fatal(got.Name, got.Tidy, err)
	}
}
func TestTidyPartialRestoreOffline(t *testing.T) {
	var offline atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if offline.Load() {
			http.Error(w, "offline", 503)
			return
		}
		fmt.Fprint(w, `[{"name":"Willow","url":"https://image.invalid/willow"}]`)
	}))
	defer srv.Close()
	cache := ramcache.New()
	defer cache.Close()
	cache.SetBudget(8 << 20)
	s, a, b := tidyPair(t, Options{ReviewCache: cache, LogoHTTP: srv.Client(), LogoIndexURL: func() string { return srv.URL }})
	tidyHome(t, s, a)
	applyGroupRule(t, s, tidyRequest{Action: "clean", All: true})
	if c, err := s.DisplayChannel(t.Context(), a.ID); err != nil || !tidyFlags(c).CleanLogo {
		t.Fatal("no initial logo", err)
	}
	offline.Store(true)
	cache.SetBudget(0)
	// Leave only Willow covered by an owner rule.
	restore := tidyRequest{Action: "clean", Restore: true, Groups: []tidyGroup{{SourceID: b.SourceID, Group: b.Group}}}
	if got := applyGroupRule(t, s, restore); got.Changed != 1 {
		t.Errorf("changed %d", got.Changed)
	}
	if c, err := s.DisplayChannel(t.Context(), a.ID); err != nil || c.Logo != "https://image.invalid/willow" {
		t.Error("lost logo", c.Logo, err)
	}
}

func TestTidyCheckboxOneProjection(t *testing.T) {
	var calls atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		fmt.Fprint(w, `[]`)
	}))
	defer srv.Close()
	// Without the optional HTTP cache, each projection consults the index once.
	s, _, _ := tidyPair(t, Options{LogoHTTP: srv.Client(), LogoIndexURL: func() string { return srv.URL }})
	req := tidyRequest{Action: "clean", All: true, Limit: 1}
	req.Revision = tidyCall(t, s, "preview", req, 200).Revision
	req.Offset = 1
	row := tidyCall(t, s, "preview", req, 200).Rows[0]
	req.Exclude = []string{row.ID}
	req.PreviousExclude = &[]string{}
	calls.Store(0)
	result := tidyCall(t, s, "preview", req, 200)
	if calls.Load() != 1 || len(result.Rows) != 1 || result.Rows[0].ID != row.ID || result.Rows[0].NextName != row.Name {
		t.Fatal(calls.Load(), result)
	}
}
