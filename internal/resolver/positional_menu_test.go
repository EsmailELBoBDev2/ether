package resolver

import (
	"context"
	"fmt"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

// plexRow is one listed position of a Plex menu: its selector and the file
// behind it ("" while no file fills the row).
type plexRow struct {
	id, file string
}

func (r plexRow) String() string { return r.id + "→" + r.file }

func plexRows(vs []core.ReleaseVariant) []plexRow {
	var out []plexRow
	for _, v := range vs {
		if v.Auto {
			continue
		}
		file := v.Release.ID
		if strings.HasPrefix(file, core.VersionSelectorPrefix) {
			file = ""
		}
		out = append(out, plexRow{id: v.ID, file: file})
	}
	return out
}

// checkSameRows fails unless got lists exactly want's positions and files.
func checkSameRows(t *testing.T, state string, got, want []plexRow) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("%s: positions moved\n got %v\nwant %v", state, got, want)
	}
}

// checkColdRows fails unless a read that does not know the release set
// (a cold search) is consistent with the warm list of the same set: it lists
// no more rows, every row it lists is the warm row at that position, and a
// row it lists without a file is the same row (its selector) as the warm one.
// A kept position then never names another file than the warm list did.
func checkColdRows(t *testing.T, state string, cold, warm []plexRow) {
	t.Helper()
	if len(cold) > len(warm) {
		t.Fatalf("%s: a cold read lists more rows than the warm list\ncold %v\nwarm %v", state, cold, warm)
	}
	for i, row := range cold {
		if row.id != warm[i].id || row.file != "" && row.file != warm[i].file {
			t.Fatalf("%s: position %d is %v cold, %v warm\ncold %v\nwarm %v", state, i+1, row, warm[i], cold, warm)
		}
	}
}

func forgetSearchCache(svc *Service) {
	svc.mu.Lock()
	clear(svc.searchCache)
	svc.mu.Unlock()
}

// The reviewer's probe (r3): the saved (verified or cached) set grows with a
// first play, background verification and rechecks. None of that may move a
// row: a kept mediaIndex must name the same file before and after.
func TestPlexRowsDoNotMoveWhenSavedCopiesChange(t *testing.T) {
	rels := []core.Release{
		rel("uhd", "The.Signal.1999.2160p.UHD.BluRay.x265.DTS-HD.MA.5.1-GRP", 40000),
		rel("hd-a", "The.Signal.1999.1080p.BluRay.x264.DTS-HD.MA.5.1-GRP", 12000),
		rel("hd-b", "The.Signal.1999.1080p.BluRay.x264.DTS-HD.MA.5.1-OTHER", 11000),
		rel("sd720", "The.Signal.1999.720p.BluRay.x264-GRP", 4000),
		rel("uhd-b", "The.Signal.1999.2160p.UHD.BluRay.x265.DTS-HD.MA.5.1-OTHER", 38000),
		rel("uhd-c", "The.Signal.1999.2160p.UHD.BluRay.x265.DTS-HD.MA.5.1-THIRD", 36000),
	}
	for _, read := range []struct {
		name string
		ctx  context.Context
	}{{"live", context.Background()}, {"local", core.WithLocalResponse(context.Background())}} {
		for _, mode := range []string{"perResolution", "default"} {
			t.Run(read.name+"/"+mode, func(t *testing.T) { probeSavedCopies(t, read.ctx, mode, rels) })
		}
	}
}

func probeSavedCopies(t *testing.T, ctx context.Context, mode string, rels []core.Release) {
	cfg := testCfg()
	cfg.Resolver.SameQualityAlternatives = 2
	if mode == "perResolution" {
		cfg.Resolver.AlternativesPerResolution = true
	}
	db := store.OpenTest(t)
	user := &core.User{ID: 7, Username: "viewer"}
	caps := appleTVCaps()
	caps.Protocol, caps.ClientID = "plex", "plex-web-client"
	req := core.ResolveRequest{Title: matrixTitle(), Client: caps, User: user}
	// The service's background workers read the saved copies too.
	var mu sync.Mutex
	var saved []core.Release
	setSaved := func(rs []core.Release) { mu.Lock(); saved = rs; mu.Unlock() }
	opts := Options{SavedVersionCandidates: func(context.Context, *core.Title) []core.Release {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(saved)
	}}
	var pick *core.ReleaseVariant
	list := func(label string) []core.ReleaseVariant {
		t.Helper()
		svc := New(&fakeIndexer{releases: rels}, fakeHealth{}, db, cfg, opts)
		defer svc.Close()
		primeSearchCache(t, svc, req.Client)
		if pick != nil {
			if err := svc.RecordViewerChoice(context.Background(), user.ID, req.Title, pick.ID, pick.Release, nil); err != nil {
				t.Fatal(err)
			}
		}
		vs, err := svc.VersionSlots(ctx, req, core.MaxVariants, true)
		if err != nil || len(vs) == 0 || !vs[0].Auto {
			t.Fatalf("%s: VersionSlots = %+v, %v", label, vs, err)
		}
		t.Logf("%s: Auto %s, rows %v", label, vs[0].Release.ID, plexRows(vs))
		return vs
	}
	first := list("nothing saved (fresh title)")
	want := plexRows(first)
	// The search found files for every configured row: none waits
	// as an empty placeholder just because nothing is saved yet.
	filled := 0
	for _, row := range want {
		if row.file != "" {
			filled++
		}
	}
	if filled < 2 {
		t.Fatalf("a fresh title lists %v: want its rows filled from the search", want)
	}
	if mode == "perResolution" {
		// The viewer picks the 1080p row, plays it past the threshold:
		// the play saves and verifies its file.
		at := slices.IndexFunc(first, func(v core.ReleaseVariant) bool {
			slot, ok := core.ParseVersionSlotSelector(v.ID)
			return ok && slot.Kind == "tier" && slot.Height == 1080 && slot.Ordinal == 0
		})
		if at < 0 || first[at].Release.ID == "" {
			t.Fatalf("no filled 1080p row in %v", want)
		}
		p := first[at]
		setSaved([]core.Release{p.Release})
		pick = &p
		got := list("viewer picked the 1080p row and played it")
		checkSameRows(t, "after the pick and play", plexRows(got), want)
		if got[0].Release.ID != p.Release.ID {
			t.Fatalf("Auto shows %s, want the remembered pick %s", got[0].Release.ID, p.Release.ID)
		}
		pick = nil
	}
	for _, state := range []struct {
		label string
		saved []core.Release
	}{
		{"only sd720 saved", []core.Release{rels[3]}},
		{"only hd-a saved (a first play verified it)", []core.Release{rels[1]}},
		{"hd-a and uhd saved (a 4K copy verified later)", []core.Release{rels[1], rels[0]}},
		{"hd-a, hd-b and uhd saved", []core.Release{rels[1], rels[2], rels[0]}},
		{"uhd and uhd-c saved", []core.Release{rels[0], rels[5]}},
		{"uhd, uhd-c and uhd-b saved (uhd-b verified later)", []core.Release{rels[0], rels[5], rels[4]}},
		{"a recheck reordered them", []core.Release{rels[4], rels[0], rels[5]}},
	} {
		setSaved(state.saved)
		checkSameRows(t, state.label, plexRows(list(state.label)), want)
	}
}

// A property test of the invariant Plex needs: the file behind a position a
// client was shown never changes because of something the viewer did not do.
// Random sequences of plays, picks, verifications, rechecks, saved-window
// rotations, new releases, removals, restarts and search-cache expiries run
// against one title. After each step:
//
//   - with the same release set, the warm list is exactly the last warm list;
//   - a cold read (no completed search) lists nothing a warm read lists
//     differently (checkColdRows);
//   - a release joining or leaving the set moves no row whose file is ahead
//     of that release in the menu's stable order: each keeps its position and
//     its file. Only rows behind it may change.
func TestPlexPositionsKeepTheirFilesProperty(t *testing.T) {
	// ETHER_POSITION_SEEDS runs more seeds (the r4 report ran 500 per mode).
	seeds := 25
	if n, err := strconv.Atoi(os.Getenv("ETHER_POSITION_SEEDS")); err == nil && n > 0 {
		seeds = n
	} else if testing.Short() {
		seeds = 8
	}
	for _, mode := range []string{"perResolution", "perSource", "default"} {
		for seed := 1; seed <= seeds; seed++ {
			t.Run(fmt.Sprintf("%s/seed%d", mode, seed), func(t *testing.T) {
				runPositionProperty(t, mode, uint64(seed))
			})
		}
	}
}

func propertyUniverse(rng *rand.Rand) []core.Release {
	tiers := []string{"2160p", "1080p", "720p"}
	sources := []string{"UHD.BluRay.REMUX.HEVC", "BluRay.x265", "WEB-DL.H.265", "BluRay.x264"}
	groups := []string{"GRP", "OTHER", "THIRD", "NEW", "TOP", "ALT"}
	var out []core.Release
	for i := range 16 {
		cut := ""
		if rng.IntN(5) == 0 {
			cut = "EXTENDED."
		}
		name := fmt.Sprintf("The.Signal.1999.%s%s.%s.DTS-HD.MA.5.1-%s%d", cut, tiers[rng.IntN(len(tiers))], sources[rng.IntN(len(sources))], groups[rng.IntN(len(groups))], i)
		size := int64(2000 + rng.IntN(60000))
		if rng.IntN(6) == 0 && len(out) > 0 {
			size = out[rng.IntN(len(out))].Size >> 20 // equal sizes need the id tie-break
		}
		out = append(out, rel(fmt.Sprintf("r%02d", i), name, size))
	}
	return out
}

func runPositionProperty(t *testing.T, mode string, seed uint64) {
	rng := rand.New(rand.NewPCG(seed, 0x5eed))
	bg := context.Background()
	local := core.WithLocalResponse(bg)
	cfg := testCfg()
	switch mode {
	case "perResolution":
		cfg.Resolver.AlternativesPerResolution = true
		cfg.Resolver.SameQualityAlternatives = 1
	case "perSource":
		cfg.Resolver.AlternativesPerSource = true
	default:
		cfg.Resolver.SameQualityAlternatives = 2
		cfg.Resolver.OfferHigherVersions = true
	}
	universe := propertyUniverse(rng)
	db := store.OpenTest(t)
	user := &core.User{ID: 7, Username: "viewer"}
	caps := appleTVCaps()
	caps.Protocol, caps.ClientID = "plex", "plex-web-client"
	base := core.ResolveRequest{Title: matrixTitle(), Client: caps, User: user}

	indexer := &fakeIndexer{releases: slices.Clone(universe[:6])}
	// saved is every saved (verified or cached) copy; the service sees the
	// first 24 of them, as the bounded query returns them.
	// The service's background workers read the window too, so each step
	// publishes it under a lock.
	var saved []core.Release
	var mu sync.Mutex
	var window []core.Release
	opts := Options{SavedVersionCandidates: func(context.Context, *core.Title) []core.Release {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(window)
	}}
	svc := New(indexer, fakeHealth{}, db, cfg, opts)
	t.Cleanup(func() { _ = svc.Close() })
	warm := false
	var played *core.Release
	resume := false
	var log []string

	search := func() []core.Release {
		indexer.mu.Lock()
		defer indexer.mu.Unlock()
		return slices.Clone(indexer.releases)
	}
	setSearch := func(rs []core.Release) {
		indexer.mu.Lock()
		indexer.releases = rs
		indexer.mu.Unlock()
	}
	readReq := func() core.ResolveRequest {
		req := base
		if played != nil {
			req.PlayedRelease, req.PlayedSelector, req.ResumePlayback = played.ID, core.KindAutoVersionID, resume
			rec := *played
			req.PlayedReleaseRecord = &rec
		}
		return req
	}
	read := func(label string) []plexRow {
		t.Helper()
		vs, err := svc.VersionSlots(local, readReq(), core.MaxVariants, true)
		if err != nil || len(vs) == 0 || !vs[0].Auto {
			t.Fatalf("%s: VersionSlots = %+v, %v\n%s", label, vs, err, strings.Join(log, "\n"))
		}
		return plexRows(vs)
	}
	ensureWarm := func() {
		t.Helper()
		if !warm {
			forgetSearchCache(svc)
			primeSearchCache(t, svc, caps)
			warm = true
		}
	}
	// ranks is the menu's stable order over the current release set.
	ranks := func() map[string]int {
		t.Helper()
		ensureWarm()
		choices, err := svc.ReleaseChoices(local, base, false)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]int{}
		for _, c := range choices {
			if c.MenuRank > 0 {
				out[c.Release.ID] = c.MenuRank
			}
		}
		return out
	}

	ensureWarm()
	ref := read("first warm read")
	if len(ref) == 0 {
		t.Fatal("the first warm read lists no rows")
	}
	for step := range 40 {
		event := ""
		var changed *core.Release
		var before map[string]int
		switch rng.IntN(10) {
		case 0: // A play of some listed file: saved, verified, resumed.
			rs := search()
			f := rs[rng.IntN(len(rs))]
			svc.RecordDeliveredAuto(bg, base, &core.Resolution{Release: f})
			saved = append(saved, f)
			played, resume = &f, rng.IntN(2) == 0
			event = "play " + f.ID
		case 1: // The viewer picks a listed row.
			var rows []plexRow
			for _, r := range ref {
				if r.file != "" {
					rows = append(rows, r)
				}
			}
			if len(rows) == 0 {
				continue
			}
			r := rows[rng.IntN(len(rows))]
			f := universe[slices.IndexFunc(universe, func(u core.Release) bool { return u.ID == r.file })]
			if err := svc.RecordViewerChoice(bg, user.ID, base.Title, r.id, f, nil); err != nil {
				t.Fatal(err)
			}
			event = "pick " + r.String()
		case 2: // Background verification saves a copy, listed or not.
			f := universe[rng.IntN(len(universe))]
			saved = append(saved, f)
			event = "verify " + f.ID
		case 3: // A recheck reorders the saved copies.
			rng.Shuffle(len(saved), func(i, j int) { saved[i], saved[j] = saved[j], saved[i] })
			event = "recheck"
		case 4: // The saved window rotates past 24 copies.
			for len(saved) < 30 {
				saved = append(saved, universe[rng.IntN(len(universe))])
			}
			k := 1 + rng.IntN(len(saved)-1)
			saved = append(saved[k:], saved[:k]...)
			event = "rotate saved window"
		case 5: // A new release arrives in the search.
			rs := search()
			var fresh []core.Release
			for _, u := range universe {
				if !slices.ContainsFunc(rs, func(r core.Release) bool { return r.ID == u.ID }) {
					fresh = append(fresh, u)
				}
			}
			if len(fresh) == 0 {
				continue
			}
			f := fresh[rng.IntN(len(fresh))]
			setSearch(append(rs, f))
			warm = false
			changed = &f
			event = "new release " + f.ID
		case 6: // A release leaves the search.
			rs := search()
			if len(rs) < 3 {
				continue
			}
			before = ranks()
			i := rng.IntN(len(rs))
			f := rs[i]
			setSearch(slices.Delete(rs, i, i+1))
			warm = false
			changed = &f
			event = "removed " + f.ID
		case 7: // A restart: a new process with an empty search cache.
			_ = svc.Close()
			svc = New(indexer, fakeHealth{}, db, cfg, opts)
			t.Cleanup(func() { _ = svc.Close() })
			warm = false
			event = "restart"
		case 8: // The search cache expires.
			forgetSearchCache(svc)
			warm = false
			event = "search cache expired"
		case 9: // The viewer stops resuming.
			played, resume = nil, false
			event = "no resume"
		}
		mu.Lock()
		window = slices.Clone(saved[:min(len(saved), 24)])
		mu.Unlock()
		log = append(log, fmt.Sprintf("%d: %s", step, event))
		label := strings.Join(log, "\n")
		if !warm && changed == nil {
			checkColdRows(t, "cold read after\n"+label, read(label), ref)
		}
		ensureWarm()
		got := read(label)
		if changed == nil {
			checkSameRows(t, label, got, ref)
			continue
		}
		// A membership change: rows ahead of the release keep their place.
		order := ranks()
		if before != nil {
			order = before
		}
		limit := order[changed.ID]
		if limit == 0 {
			// The release is not part of this client's set: nothing moves.
			checkSameRows(t, label, got, ref)
			continue
		}
		for i, row := range ref {
			if row.file == "" || order[row.file] == 0 || order[row.file] >= limit {
				continue
			}
			if i >= len(got) || got[i] != row {
				t.Fatalf("%s: position %d (%v, ahead of %s) moved\n got %v\nwas %v", label, i+1, row, changed.ID, got, ref)
			}
		}
		ref = got
	}
}
