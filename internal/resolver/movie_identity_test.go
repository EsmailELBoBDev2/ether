package resolver

import (
	"slices"
	"strings"
	"testing"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

const twoTowersPrimary = "The.Lord.of.the.Rings.The.Two.Towers.2002.Extended.Edition.2160p.MAX.WEB-DL.TrueHD.7.1.DV.H.265-FLUX"

func twoTowersTitle() *core.Title {
	return &core.Title{
		Key: core.MovieKey(121), Type: core.TypeMovie, Title: "The Lord of the Rings: The Two Towers",
		IDs: core.IDs{TMDB: 121, IMDB: "tt0167261"}, Year: 2002,
		AlternativeTitles: []string{"The Two Towers", "LOTR: The Two Towers", "Le Seigneur des anneaux : Les Deux Tours"},
	}
}

func TestMovieReleaseTitleWithReportedID(t *testing.T) {
	for _, tc := range []struct {
		name, wanted, release, reason string
	}{
		{"full title", "", twoTowersPrimary, ""},
		{"subtitle alias", "", "The.Two.Towers.2002.1080p.BluRay", ""},
		{"initialism alias", "", "L.O.T.R.The.Two.Towers.2002.1080p.BluRay", ""},
		{"translated alias", "", "Le.Seigneur.des.anneaux.Les.Deux.Tours.2002.1080p.BluRay", ""},
		{"stylised title", "", "The.Lord.Of.The.Rings-.The.Two.Towers.2002.br.remux.multi.avc-pir8", ""},
		{"original title", "", "Der.Herr.der.Ringe.Die.zwei.Türme.2002.1080p.BluRay", ""},
		{"obfuscated title with usable info", "", "a1b2c3d4e5f6g7h8.1080p.BluRay", ""},
		{"same-year different movie", "", "The.Ring.2002.1080p.BluRay", "title mismatch"},
		{"different title with no shared words", "", "Signs.2002.1080p.BluRay", "title mismatch"},
		{"shared prefix", "Up", "Upgrade.2002.1080p.BluRay", "title mismatch"},
		{"shared words", "It", "It.Follows.2002.1080p.BluRay", "title mismatch"},
		{"shared plural", "The Rings of Power", "Ring.2002.1080p.BluRay", "title mismatch"},
		{"literal short title", "It", "It.2002.1080p.BluRay", ""},
		{"known alias with wrong year", "", "The.Two.Towers.2009.1080p.BluRay", "year mismatch"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			title := twoTowersTitle()
			title.OriginalTitle = "Der Herr der Ringe: Die zwei Türme"
			if tc.wanted != "" {
				title.Title = tc.wanted
				title.OriginalTitle, title.AlternativeTitles = "", nil
			}
			r := withParsed(core.Release{Name: tc.release, TitleIDs: title.IDs})
			got := rejectIdentity(r, title, searchRequestFor(title), "en-US")
			if (tc.reason == "" && got != "") || !strings.HasPrefix(got, tc.reason) {
				t.Fatalf("parsed as %q, rejection %q, want %q", r.Info.Title, got, tc.reason)
			}
		})
	}
}

func TestTwoTowersResolverAndFailoverRejectRing(t *testing.T) {
	title := twoTowersTitle()
	primary := withParsed(rel("primary", twoTowersPrimary, 18000))
	theatrical := withParsed(rel("theatrical", "The.Lord.of.the.Rings-.The.Two.Towers.2002.br.remux.multi.avc-pir8", 12000))
	backup := withParsed(rel("backup", "The.Lord.of.the.Rings.The.Two.Towers.2002.1080p.BluRay.x264-OFT", 8000))
	wrong := []core.Release{
		rel("ring-remux", "The.Ring.2002.BluRay.1080p.DTS-HD.MA.5.1.AVC.REMUX-FraMeSToR", 12000),
		rel("ring-proper", "The.Ring.2002.PROPER.UHD.BluRay.2160p.DDP.5.1.DV.HDR.x265-hallowed", 18000),
		rel("ring-repack", "The.Ring.2002.REPACK.UHD.BluRay.1080p.DDP.5.1.DoVi.HDR10.x265-SM737", 12000),
		rel("ring-replacement", "The.Ring.2002.2160p.ATVP.PMTP.WEB-DL.DD.5.1.DV.HDR.H.265-PiRaTeS", 18000),
	}
	for i := range wrong {
		wrong[i] = withParsed(wrong[i])
		wrong[i].TitleIDs = title.IDs
	}
	idx := &fakeIndexer{releases: append(slices.Clone(wrong), primary, theatrical, backup)}
	svc := New(idx, fakeHealth{}, store.OpenTest(t), testCfg(), Options{})
	defer svc.Close()
	req := core.ResolveRequest{Title: title, Client: webCaps()}
	first, err := svc.Resolve(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	isWrong := func(r core.Release) bool { return strings.HasPrefix(r.ID, "ring-") }
	if isWrong(first.Release) || slices.ContainsFunc(first.Alternates, isWrong) {
		t.Fatalf("initial resolution included The Ring: %+v", first)
	}

	// Simulate a previously saved alternate list from a build with the bug.
	// Playback alternates consume this list and the same populated search cache.
	retained := &core.Resolution{Release: theatrical, Alternates: append(slices.Clone(wrong), backup)}
	alts := svc.PlaybackAlternates(t.Context(), req, svc.ProfileFor(req.Client, req.User), retained)
	if len(alts) != 1 || alts[0].ID != "backup" {
		t.Fatalf("alternate list = %+v, want only the theatrical backup", alts)
	}
	// Fast failover and standby can open retained alternates without reranking.
	// The playback open boundary calls this same resolver check before opening.
	for _, r := range wrong {
		if !svc.MovieReleaseTitleConflicts(t.Context(), title, r) || svc.RememberedReleaseAllowed(t.Context(), title, r) {
			t.Errorf("accepted old alternate %s", r.ID)
		}
	}
	if svc.MovieReleaseTitleConflicts(t.Context(), title, backup) || !svc.RememberedReleaseAllowed(t.Context(), title, backup) {
		t.Fatal("correct backup rejected")
	}
}

func TestMovieTitleVerdictMigrationClearsOnlyMovieAliases(t *testing.T) {
	ctx := t.Context()
	db, err := store.OpenMemory(store.WithMigrationCeiling(ctx, map[string]int{"resolver": 27}))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	_, err = db.ExecContext(ctx, `INSERT INTO resolver_release_titles
		(media_type, language, normalized_title, tmdb_id, updated_at, expires_at)
		VALUES ('movie', 'en-US', 'ring', 121, 1, 2), ('show', 'en-US', 'simpsons', 456, 1, 2)`)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	var movies, shows int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM resolver_release_titles WHERE media_type = 'movie'`).Scan(&movies); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM resolver_release_titles WHERE media_type = 'show'`).Scan(&shows); err != nil {
		t.Fatal(err)
	}
	if movies != 0 || shows != 1 {
		t.Fatalf("persisted verdicts: %d movies, %d shows", movies, shows)
	}
}
