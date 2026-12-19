package resolver

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend/kit/quality"
	"github.com/braedonsaunders/ether/internal/store"
)

// Plex names a version by its position in the Media list (mediaIndex), and
// Plex apps can send a position they kept from an earlier list. Every row
// behind Auto must therefore name the same file whatever Auto presents: the
// ranked winner, the viewer's remembered pick, the copy that last played on
// Auto, the release being resumed, or the winner after a restart. A pick made
// on any of those lists must still open the file it named.
func TestPlexEditionMenuOrderIsStableAcrossAutoChanges(t *testing.T) {
	for _, tc := range []struct {
		name string
		rels []core.Release
		// cuts lists the cut of each release when the menu labels cuts.
		cuts map[string]string
		min  int
	}{
		{
			name: "two copies of each cut",
			rels: []core.Release{
				rel("theatrical-a", "The.Signal.1999.2160p.UHD.BluRay.x265.DTS-HD.MA.5.1-GRP", 40000),
				rel("theatrical-b", "The.Signal.1999.2160p.UHD.BluRay.x265.DTS-HD.MA.5.1-OTHER", 38000),
				rel("extended-a", "The.Signal.1999.EXTENDED.2160p.UHD.BluRay.x265.DTS-HD.MA.5.1-GRP", 35000),
				rel("extended-b", "The.Signal.1999.EXTENDED.2160p.UHD.BluRay.x265.DTS-HD.MA.5.1-OTHER", 33000),
			},
			cuts: map[string]string{"theatrical-a": "Theatrical", "theatrical-b": "Theatrical", "extended-a": "Extended", "extended-b": "Extended"},
			min:  2,
		},
		{
			name: "no cut, two copies of the same quality",
			rels: []core.Release{
				rel("copy-a", "The.Signal.1999.2160p.UHD.BluRay.x265.DTS-HD.MA.5.1-GRP", 40000),
				rel("copy-b", "The.Signal.1999.2160p.UHD.BluRay.x265.DTS-HD.MA.5.1-OTHER", 38000),
			},
			min: 1,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkPlexMenuStable(t, tc.rels, tc.cuts, tc.min)
		})
	}
}

func checkPlexMenuStable(t *testing.T, rels []core.Release, cuts map[string]string, minRows int) {
	ctx := context.Background()
	cfg := testCfg()
	db := store.OpenTest(t)
	user := &core.User{ID: 7, Username: "viewer"}
	caps := appleTVCaps()
	caps.Protocol, caps.ClientID = "plex", "plex-web-client"
	base := core.ResolveRequest{Title: matrixTitle(), Client: caps, User: user}

	newService := func() *Service {
		svc := New(&fakeIndexer{releases: rels}, fakeHealth{}, db, cfg, Options{})
		t.Cleanup(func() { _ = svc.Close() })
		primeSearchCache(t, svc, base.Client)
		return svc
	}
	menu := func(svc *Service, req core.ResolveRequest) []core.ReleaseVariant {
		t.Helper()
		vs, err := svc.VersionSlots(ctx, req, core.MaxVariants, true)
		if err != nil || len(vs) == 0 || !vs[0].Auto {
			t.Fatalf("VersionSlots = %+v, %v", vs, err)
		}
		// The Plex frontend orders every configured menu this way.
		return quality.OrderedVersionMenu(vs)
	}
	// rows is the file behind each position after Auto, with its selector.
	rows := func(vs []core.ReleaseVariant) []string {
		var out []string
		for i, v := range vs[1:] {
			out = append(out, fmt.Sprintf("%d:%s|%s|%s", i+1, v.ID, v.Release.ID, v.MenuEdition))
		}
		return out
	}
	opens := func(svc *Service, req core.ResolveRequest, row core.ReleaseVariant) {
		t.Helper()
		open := req
		open.Prefer, open.PreferredOnly = row.ID, true
		open.PlayedRelease, open.PlayedSelector, open.PlayedReleaseRecord, open.ResumePlayback = "", "", nil, false
		if res, err := svc.Resolve(ctx, open); err != nil || res == nil || res.Release.ID != row.Release.ID {
			t.Fatalf("row %s opened %+v, %v; want %s", row.ID, res, err, row.Release.ID)
		}
	}

	first := menu(newService(), base)
	want := rows(first)
	if len(first)-1 < minRows {
		t.Fatalf("first menu %v: want at least %d rows after Auto", want, minRows)
	}
	for _, v := range first[1:] {
		if cut, ok := cuts[v.Release.ID]; ok && v.MenuEdition != cut {
			t.Fatalf("row %s is labelled %q, want %q: %v", v.Release.ID, v.MenuEdition, cut, want)
		}
	}
	if len(cuts) > 0 {
		labelled := map[string]bool{}
		for _, v := range first[1:] {
			labelled[v.MenuEdition] = true
		}
		if !labelled["Theatrical"] || !labelled["Extended"] {
			t.Fatalf("first menu %v: want a Theatrical and an Extended row", want)
		}
	}
	files := map[string]core.Release{}
	for _, v := range first {
		if v.Release.ID != "" && !core.IsAutoVersionSelector(v.Release.ID) && !core.IsExplicitVersionSlotSelector(v.Release.ID) {
			files[v.Release.ID] = v.Release
		}
	}
	for _, r := range rels {
		files[r.ID] = r
	}
	// Every position of the first list names the same row and file. While
	// Auto presents another file, the anchor (the file Auto first showed)
	// keeps its own row after all of them.
	anchor := first[0].Release.ID
	same := func(state string, got []core.ReleaseVariant) {
		t.Helper()
		g := rows(got)
		extra := len(g) - len(want)
		if extra < 0 || !slices.Equal(g[:len(want)], want) {
			t.Fatalf("%s: the menu listed\n%v\nfirst\n%v", state, g, want)
		}
		moved := got[0].Release.ID != anchor
		if moved && (extra != 1 || got[len(got)-1].Release.ID != anchor) || !moved && extra != 0 {
			t.Fatalf("%s (Auto %s): want the anchor %s listed last only while Auto shows another file:\n%v",
				state, got[0].Release.ID, anchor, g)
		}
	}

	svc := newService()
	same("a second read", menu(svc, base))

	// A remembered pick of every row: Auto shows the pick, no row moves,
	// and every kept position still opens its file.
	for i, picked := range first[1:] {
		svc := newService()
		if err := svc.RecordViewerChoice(ctx, user.ID, base.Title, picked.ID, picked.Release, nil); err != nil {
			t.Fatal(err)
		}
		got := menu(svc, base)
		if got[0].Release.ID != picked.Release.ID {
			t.Fatalf("after picking row %d Auto shows %s, want the remembered %s", i+1, got[0].Release.ID, picked.Release.ID)
		}
		same(fmt.Sprintf("remembered row %d (%s)", i+1, picked.Release.ID), got)
		for _, row := range got[1:] {
			opens(svc, base, row)
		}
		if _, err := svc.ClearViewerChoice(ctx, user.ID, base.Title, "title"); err != nil {
			t.Fatal(err)
		}
	}

	for _, id := range slices.Sorted(func(yield func(string) bool) {
		for id := range files {
			if !yield(id) {
				return
			}
		}
	}) {
		file := files[id]
		// The last Auto play delivered this copy.
		svc := newService()
		svc.RecordDeliveredAuto(ctx, base, &core.Resolution{Release: file})
		got := menu(svc, base)
		if got[0].Release.ID != file.ID {
			t.Fatalf("after Auto played %s it shows %s", file.ID, got[0].Release.ID)
		}
		same("Auto last played "+file.ID, got)

		// Resuming this copy.
		resume := base
		resume.PlayedRelease, resume.PlayedSelector, resume.ResumePlayback = file.ID, core.KindAutoVersionID, true
		rec := file
		resume.PlayedReleaseRecord = &rec
		got = menu(newService(), resume)
		if got[0].Release.ID != file.ID {
			t.Fatalf("resuming %s Auto shows %s", file.ID, got[0].Release.ID)
		}
		same("resuming "+file.ID, got)
	}

	// A restart (an upgrade) keeps the list.
	same("a restart", menu(newService(), base))
}

// The resolver marks the releases a bounded Plex list must always list: the
// owner's pin, the viewer's remembered pick and the release being resumed. A
// remembered exact release stays listed while an owner pin overrides it.
func TestReleaseChoicesMarkChosenReleasesAlwaysListed(t *testing.T) {
	ctx := context.Background()
	rels := []core.Release{
		rel("pinned", "The.Signal.1999.1080p.BluRay.x264.DTS-HD.MA.5.1-PIN", 12000),
		rel("ready-1", "The.Signal.1999.1080p.BluRay.x264.DTS-HD.MA.5.1-ONE", 11000),
		rel("ready-2", "The.Signal.1999.1080p.BluRay.x264.DTS-HD.MA.5.1-TWO", 10000),
		rel("ready-3", "The.Signal.1999.1080p.BluRay.x264.DTS-HD.MA.5.1-THREE", 9000),
		rel("remembered", "The.Signal.1999.1080p.WEB-DL.DDP5.1.H.264-MINE", 6000),
		rel("resumed", "The.Signal.1999.1080p.WEB-DL.DDP5.1.H.264-RESUME", 5000),
	}
	db := store.OpenTest(t)
	svc := New(&fakeIndexer{releases: rels}, fakeHealth{}, db, testCfg(), Options{})
	t.Cleanup(func() { _ = svc.Close() })
	user := &core.User{ID: 7, Username: "viewer"}
	caps := webCaps()
	caps.Protocol = "plex"
	req := core.ResolveRequest{Title: matrixTitle(), Client: caps, User: user}
	primeSearchCache(t, svc, caps)
	if _, err := svc.Pin(ctx, req.Title.Key, "The Signal (1999)", rels[0], ""); err != nil {
		t.Fatal(err)
	}
	if err := svc.RecordViewerChoice(ctx, user.ID, req.Title, "remembered", rels[4], nil); err != nil {
		t.Fatal(err)
	}
	req.PlayedRelease, req.PlayedSelector = "resumed", "resumed"
	choices, err := svc.ReleaseChoices(ctx, req, false)
	if err != nil {
		t.Fatal(err)
	}
	kept := map[string]bool{}
	for _, v := range choices {
		if v.AlwaysListed {
			kept[v.Release.ID] = true
		}
	}
	if !kept["pinned"] || !kept["remembered"] || !kept["resumed"] || len(kept) != 3 {
		t.Fatalf("always listed %v, want the pin, the remembered pick and the resumed release", kept)
	}
}

// A Plex detail read lists the same rows, with the same selectors and files,
// whether it reads the worker's snapshot (warm), computes the menu itself
// (cold detail), or runs after a restart. The lab saw the same Media id name
// different releases between those reads.
func TestPlexMenuIsTheSameColdAndWarm(t *testing.T) {
	ctx := context.Background()
	rels := []core.Release{
		rel("theatrical-a", "The.Signal.1999.2160p.UHD.BluRay.x265.DTS-HD.MA.5.1-GRP", 40000),
		rel("theatrical-b", "The.Signal.1999.2160p.UHD.BluRay.x265.DTS-HD.MA.5.1-OTHER", 38000),
		rel("extended-a", "The.Signal.1999.EXTENDED.2160p.UHD.BluRay.x265.DTS-HD.MA.5.1-GRP", 35000),
		rel("extended-b", "The.Signal.1999.EXTENDED.2160p.UHD.BluRay.x265.DTS-HD.MA.5.1-OTHER", 33000),
	}
	db := store.OpenTest(t)
	user := &core.User{ID: 7, Username: "viewer"}
	caps := appleTVCaps()
	caps.Protocol, caps.ClientID = "plex", "plex-web-client"
	req := core.ResolveRequest{Title: matrixTitle(), Client: caps, User: user}
	newService := func() *Service {
		svc := New(&fakeIndexer{releases: rels}, fakeHealth{}, db, testCfg(), Options{})
		t.Cleanup(func() { _ = svc.Close() })
		primeSearchCache(t, svc, req.Client)
		return svc
	}
	read := func(svc *Service, ctx context.Context) []string {
		t.Helper()
		vs, err := svc.VersionSlots(ctx, req, core.MaxVariants, true)
		if err != nil || len(vs) == 0 || !vs[0].Auto {
			t.Fatalf("VersionSlots = %+v, %v", vs, err)
		}
		var out []string
		for i, v := range quality.OrderedVersionMenu(vs) {
			out = append(out, fmt.Sprintf("%d:%s|%s", i, v.ID, v.Release.ID))
		}
		return out
	}
	local := core.WithLocalResponse(ctx)
	cold := core.WithColdDetail(local, req.Title.Key)

	svc := newService()
	want := read(svc, ctx) // computes and publishes the snapshot
	if len(want) < 3 {
		t.Fatalf("menu %v: want Auto and at least two rows", want)
	}
	for name, got := range map[string][]string{
		"warm snapshot read": read(svc, local),
		"cold detail read":   read(svc, cold),
		"restart, cold read": read(newService(), cold),
	} {
		if !slices.Equal(got, want) {
			t.Fatalf("%s listed\n%v\nwant\n%v", name, got, want)
		}
	}

	// A remembered pick moves Auto only. The snapshot published while Auto
	// showed the pick lists the same rows as a cold read afterwards.
	svc = newService()
	first := quality.OrderedVersionMenu(mustSlots(t, svc, ctx, req))
	if err := svc.RecordViewerChoice(ctx, user.ID, req.Title, first[1].ID, first[1].Release, nil); err != nil {
		t.Fatal(err)
	}
	warm := read(svc, ctx)
	if got := read(svc, cold); !slices.Equal(got, warm) {
		t.Fatalf("with a remembered pick the cold read listed\n%v\nwarm\n%v", got, warm)
	}
	if len(warm) < len(want) || !slices.Equal(warm[1:len(want)], want[1:]) {
		t.Fatalf("with a remembered pick the rows were\n%v\nbefore\n%v", warm, want)
	}
}

func mustSlots(t *testing.T, svc *Service, ctx context.Context, req core.ResolveRequest) []core.ReleaseVariant {
	t.Helper()
	vs, err := svc.VersionSlots(ctx, req, core.MaxVariants, true)
	if err != nil || len(vs) == 0 {
		t.Fatalf("VersionSlots = %+v, %v", vs, err)
	}
	return vs
}
