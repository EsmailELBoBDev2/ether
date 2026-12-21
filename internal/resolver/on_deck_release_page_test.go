package resolver

import (
	"context"
	"testing"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
	"github.com/braedonsaunders/ether/internal/vault"
)

func TestOnDeckReleasePageReusesColdSetsAndVaultMisses(t *testing.T) {
	ctx := t.Context()
	db := store.OpenTest(t)
	lib, err := vault.Open(ctx, vault.Options{DB: db, Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	s := New(nil, nil, db, testCfg(), Options{Vault: lib})
	defer s.Close()

	titles := []core.Title{
		{Key: core.MovieKey(4100), Type: core.TypeMovie, Title: "Feature"},
		{Key: core.EpisodeKey(4101, 1, 1), Type: core.TypeEpisode, Title: "Pilot", ShowKey: core.ShowKey(4101), ShowTitle: "Series", Season: 1, Episode: 1},
		{Key: core.MovieKey(4102), Type: core.TypeMovie, Title: "Unknown"},
	}
	insertIdentityPageRelease(t, s, titles[0].Key, "newer", 2, 1, core.Release{ID: "newer"})
	insertIdentityPageRelease(t, s, titles[0].Key, "first", 1, 1, core.Release{ID: "first"})
	insertIdentityPageRelease(t, s, titles[1].Key, "episode", 1, 1, core.Release{ID: "episode"})

	readCtx, stats := store.WithQueryStats(ctx)
	page := s.WithOnDeckReleasePage(readCtx, titles)
	// The episode identity pass also asks for this set.
	page = s.withReleaseSetPage(page, []core.RatingKey{titles[1].Key})
	for i, want := range []int{2, 1, 0} {
		title := &titles[i]
		req := core.ResolveRequest{Title: title, Client: core.ClientCaps{Protocol: "plex"}}
		stamp := s.detailSearchExpiry(page, req)
		members, _, known := s.releaseSetFor(page, title.Key)
		if len(members) != want || known != (want != 0) {
			t.Fatalf("%s set = %+v, known=%v", title.Key, members, known)
		}
		if i == 0 && (members[0].rel.ID != "first" || members[1].rel.ID != "newer") {
			t.Fatalf("movie set changed order: %+v", members)
		}
		if current := s.detailSearchExpiry(context.Background(), req); !stamp.Equal(current) {
			t.Fatalf("%s page stamp %v differs from published stamp %v", title.Key, stamp, current)
		}
		for range 2 {
			releases := s.withVaultVersionSources(page, title, nil)
			if len(releases) != 0 {
				t.Fatalf("%s has unexpected vault releases: %+v", title.Key, releases)
			}
		}
	}
	if got := stats.Queries(); got != 2 {
		t.Fatalf("deck read %d statements, want one release-set batch and one vault batch", got)
	}

	req := core.ResolveRequest{Title: &titles[0], Client: core.ClientCaps{Protocol: "plex"}}
	prior := s.detailSearchExpiry(page, req)
	insertIdentityPageRelease(t, s, req.Title.Key, "remote", 3, 1, core.Release{ID: "remote"})
	s.dropReleaseSet(req.Title.Key)
	if next := s.detailSearchExpiry(page, req); prior.Equal(next) {
		t.Fatal("positional stamp missed a release-set invalidation")
	}
	members, _, _ := s.releaseSetFor(page, req.Title.Key)
	if len(members) != 3 || members[2].rel.ID != "remote" {
		t.Fatalf("invalidation did not refresh release-set members: %+v", members)
	}
}
