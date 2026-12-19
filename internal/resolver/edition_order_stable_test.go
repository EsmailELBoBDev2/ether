package resolver

import (
	"context"
	"slices"
	"testing"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend/kit/quality"
	"github.com/braedonsaunders/ether/internal/store"
)

// Plex names a version by its position in the Media list (mediaIndex), and
// Plex apps can send a position they kept from an earlier list. A title with
// a Theatrical and an Extended cut must therefore list the same rows in the
// same order whatever Auto currently presents: the ranked winner, the
// viewer's remembered pick, or the copy that last played. A pick made on the
// old list must still name the same version.
func TestPlexEditionMenuOrderIsStableAcrossAutoChanges(t *testing.T) {
	ctx := context.Background()
	cfg := testCfg()
	rels := []core.Release{
		rel("theatrical-uhd", "The.Signal.1999.2160p.UHD.BluRay.x265.DTS-HD.MA.5.1-GRP", 40000),
		rel("extended-uhd", "The.Signal.1999.EXTENDED.2160p.UHD.BluRay.DD5.1.x265-GRP", 35000),
	}
	db := store.OpenTest(t)
	user := &core.User{ID: 7, Username: "viewer"}
	caps := appleTVCaps()
	caps.Protocol, caps.ClientID = "plex", "plex-web-client"
	req := core.ResolveRequest{Title: matrixTitle(), Client: caps, User: user}

	newService := func() *Service {
		svc := New(&fakeIndexer{releases: rels}, fakeHealth{}, db, cfg, Options{})
		t.Cleanup(func() { _ = svc.Close() })
		primeSearchCache(t, svc, req.Client)
		return svc
	}
	menu := func(svc *Service) []core.ReleaseVariant {
		t.Helper()
		vs, err := svc.VersionSlots(ctx, req, core.MaxVariants, true)
		if err != nil || len(vs) == 0 || !vs[0].Auto {
			t.Fatalf("VersionSlots = %+v, %v", vs, err)
		}
		// The Plex frontend orders every configured menu this way.
		return quality.OrderedVersionMenu(vs)
	}
	rows := func(vs []core.ReleaseVariant) []string {
		var out []string
		for _, v := range vs[1:] {
			out = append(out, v.Release.ID+"|"+v.MenuEdition)
		}
		return out
	}

	svc := newService()
	first := menu(svc)
	want := rows(first)
	if len(first) < 3 {
		t.Fatalf("first menu %v: want Auto, Theatrical and Extended rows", want)
	}
	editions := map[string]string{}
	for _, v := range first[1:] {
		editions[v.MenuEdition] = v.Release.ID
	}
	if editions["Theatrical"] != "theatrical-uhd" || editions["Extended"] != "extended-uhd" {
		t.Fatalf("first menu %v: want a Theatrical and an Extended row", want)
	}
	if again := rows(menu(svc)); !slices.Equal(again, want) {
		t.Fatalf("second read listed %v, first %v", again, want)
	}

	// The viewer picks the second row (mediaIndex=1), whichever cut it is.
	picked := first[1]
	if err := svc.RecordViewerChoice(ctx, user.ID, req.Title, picked.ID, picked.Release, nil); err != nil {
		t.Fatal(err)
	}
	remembered := menu(svc)
	if !remembered[0].Remembered || remembered[0].Release.ID != picked.Release.ID {
		t.Fatalf("Auto = %s (remembered=%v), want the remembered pick %s",
			remembered[0].Release.ID, remembered[0].Remembered, picked.Release.ID)
	}
	if got := rows(remembered); !slices.Equal(got, want) {
		t.Fatalf("after the pick the menu listed %v, before %v", got, want)
	}
	// The kept position still opens the version picked on the old list.
	open := req
	open.Prefer, open.PreferredOnly = remembered[1].ID, true
	if res, err := svc.Resolve(ctx, open); err != nil || res == nil || res.Release.ID != picked.Release.ID {
		t.Fatalf("mediaIndex=1 opened %+v, %v; want %s", res, err, picked.Release.ID)
	}

	// Auto showing the other cut, as after a recent Auto play of it, moves
	// no row either.
	other := first[2].Release
	svc.RecordDeliveredAuto(ctx, req, &core.Resolution{Release: other})
	if got := rows(menu(svc)); !slices.Equal(got, want) {
		t.Fatalf("with Auto on %s the menu listed %v, want %v", other.ID, got, want)
	}

	// A restart (an upgrade) keeps the order.
	if got := rows(menu(newService())); !slices.Equal(got, want) {
		t.Fatalf("after a restart the menu listed %v, want %v", got, want)
	}
}
