package plex

import (
	"slices"
	"strings"
	"testing"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/frontends/plex/model"
)

func homeOneBlockOn(s *Server) {
	s.mutateHost(func(h *frontend.Host) {
		h.HostConfig = func() config.Config {
			var c config.Config
			c.Plex.HomeOneBlock = true
			return c
		}
	})
}

// With plex.homeOneBlock on, a Plex app that loads Home one pinned library
// at a time gets the whole page in the first library's answer, in the
// page's order, and nothing from the other libraries.
func TestHomeOneBlockKeepsPageOrderAcrossLibraries(t *testing.T) {
	f := scopedHomeCollectionsFixture(t, "trending-movies", "trending-series", "latest-movies", "latest-series")
	homeOneBlockOn(f.srv)

	first := hubRows(t, f.get(t, "/hubs/promoted?contentDirectoryID=1&pinnedContentDirectoryID=1,2&excludeContinueWatching=1&count=20", iosHomeHeaders()...).Body.Bytes())
	var got []string
	for _, r := range first {
		got = append(got, r.ID)
	}
	want := []string{"collection.trending-movies@1", "collection.trending-series@2", "collection.latest-movies@1", "collection.latest-series@2"}
	if !slices.Equal(got, want) {
		t.Fatalf("first pinned library rows = %v, want %v", got, want)
	}
	if rest := hubRows(t, f.get(t, "/hubs/promoted?contentDirectoryID=2&pinnedContentDirectoryID=1,2&excludeContinueWatching=1&count=20", iosHomeHeaders()...).Body.Bytes()); len(rest) != 0 {
		t.Fatalf("second pinned library should answer empty, got %+v", rest)
	}
}

func TestMergeLibraryPiecesInterleavesCombinedRow(t *testing.T) {
	items := func(keys ...string) []model.Metadata {
		out := make([]model.Metadata, len(keys))
		for i, k := range keys {
			out[i] = model.Metadata{RatingKey: k}
		}
		return out
	}
	rows := []model.Hub{
		{HubIdentifier: "trending@1", Type: "movie", Title: "Trending", HubKey: "/library/metadata/m1,m2,m3", Key: "/hubs/items?identifier=trending%401", More: true, Metadata: items("m1", "m2", "m3")},
		{HubIdentifier: "home.continue", Type: "mixed", Metadata: items("c1")},
		{HubIdentifier: "trending@2", Type: "show", Title: "Trending", Metadata: items("s1", "m2", "s2")},
		{HubIdentifier: "x.r1234abcd@1", Library: 1, Type: "movie", Metadata: items("p1")},
		{HubIdentifier: "x.r1234abcd@2", Library: 2, Type: "show", Metadata: items("p2")},
	}
	layoutIDs := map[string]string{
		"trending@1": "trending", "trending@2": "trending",
		"x.r1234abcd@1": "x.r1234abcd", "x.r1234abcd@2": "x.r1234abcd",
	}
	got := mergeLibraryPieces(rows, layoutIDs)
	var ids []string
	for _, h := range got {
		ids = append(ids, h.HubIdentifier)
	}
	if want := []string{"trending@1", "home.continue", "x.r1234abcd@1", "x.r1234abcd@2"}; !slices.Equal(ids, want) {
		t.Fatalf("rows = %v, want %v", ids, want)
	}
	merged := got[0]
	var keys []string
	for _, m := range merged.Metadata {
		keys = append(keys, m.RatingKey)
	}
	if want := []string{"m1", "s1", "m2", "m3", "s2"}; !slices.Equal(keys, want) {
		t.Fatalf("merged items = %v, want %v", keys, want)
	}
	if merged.Type != "mixed" || merged.Size != 5 || merged.More || merged.TotalSize == nil || *merged.TotalSize != 5 {
		t.Fatalf("merged shape: type %q size %d more %v total %v", merged.Type, merged.Size, merged.More, merged.TotalSize)
	}
	if merged.HubKey != "/library/metadata/m1,s1,m2,m3,s2" || merged.Key != merged.HubKey {
		t.Fatalf("merged keys: hubKey %q key %q", merged.HubKey, merged.Key)
	}
	if rows[0].Size != 0 || len(rows[0].Metadata) != 3 {
		t.Fatal("merge changed the input row")
	}
}

// What's On is the Live TV provider's promoted hub; it follows the Home
// page's Live row. The Live TV tab keeps its On Now hub.
func TestLivePromotedHubFollowsHomeLiveRow(t *testing.T) {
	f, _, _ := liveFixture(t)
	promoted := liveProviderPath + "/hubs/discover?promoted=1&includeTypeFirst=1"
	if body := f.get(t, promoted, jsonAccept...).Body.String(); !strings.Contains(body, "livetv.onnow") {
		t.Fatalf("promoted On Now absent while the Live row shows: %s", body)
	}
	f.srv.setRecommender(&hiddenHomeRows{&fakeRecommender{}})
	if body := f.get(t, promoted, jsonAccept...).Body.String(); strings.Contains(body, "livetv.onnow") {
		t.Fatalf("promoted On Now served with the Live row hidden: %s", body)
	}
	if body := f.get(t, liveProviderPath+"/hubs/discover", jsonAccept...).Body.String(); !strings.Contains(body, "livetv.onnow") {
		t.Fatalf("Live TV tab lost On Now: %s", body)
	}
}
