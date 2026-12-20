package resolver

import (
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

const twoTowersPrimary = "The.Lord.of.the.Rings.The.Two.Towers.2002.Extended.Edition.2160p.MAX.WEB-DL.TrueHD.7.1.DV.H.265-FLUX"

func twoTowersTitle() *core.Title {
	return &core.Title{
		Key: core.MovieKey(121), Type: core.TypeMovie, Title: "The Lord of the Rings: The Two Towers",
		IDs: core.IDs{TMDB: 121, IMDB: "tt0167261"}, Year: 2002,
		AlternativeTitles: []string{"The Two Towers", "LOTR", "LOTR: The Two Towers", "Le Seigneur des anneaux : Les Deux Tours"},
	}
}

func TestMovieReleaseTitleWithReportedID(t *testing.T) {
	for _, tc := range []struct {
		name, wanted, release, reason string
	}{
		{"full title", "", twoTowersPrimary, ""},
		{"subtitle alias", "", "The.Two.Towers.2002.1080p.BluRay", ""},
		{"watermarked catalogue alias", "", "www.1TamilMV.de - The.Two.Towers.2002.1080p.BluRay", ""},
		{"initialism alias", "", "L.O.T.R.The.Two.Towers.2002.1080p.BluRay", ""},
		{"standalone catalogue alias", "", "LOTR.2002.1080p.BluRay", ""},
		{"translated alias", "", "Le.Seigneur.des.anneaux.Les.Deux.Tours.2002.1080p.BluRay", ""},
		{"stylised title", "", "The.Lord.Of.The.Rings-.The.Two.Towers.2002.br.remux.multi.avc-pir8", ""},
		{"original title", "", "Der.Herr.der.Ringe.Die.zwei.Türme.2002.1080p.BluRay", ""},
		{"obfuscated title with usable info", "", "a1b2c3d4e5f6g7h8.1080p.BluRay", ""},
		{"same-year different movie", "", "The.Ring.2002.1080p.BluRay", "title mismatch"},
		{"watermarked same-year different movie", "", "www.5MovieRulz.company - The.Ring.2002.1080p.BluRay", "title mismatch"},
		{"different title with no shared words", "", "Signs.2002.1080p.BluRay", "title mismatch"},
		{"shared prefix", "Up", "Upgrade.2002.1080p.BluRay", "title mismatch"},
		{"shared words", "It", "It.Follows.2002.1080p.BluRay", "title mismatch"},
		{"shared plural", "The Rings of Power", "Ring.2002.1080p.BluRay", "title mismatch"},
		{"literal short title", "It", "It.2002.1080p.BluRay", ""},
		{"known alias with wrong year", "", "The.Two.Towers.2009.1080p.BluRay", "year mismatch"},
		{"watermarked alias with wrong year", "", "www.1TamilMV.de - The.Two.Towers.2009.1080p.BluRay", "year mismatch"},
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
	// The other recognizable titles from the same decision. The support
	// record withheld the names of two candidates, so there is no title to replay for those.
	otherNames := []string{
		"The.Lord.Of.The.Rings.The.Two.Towers.2002.Theatrical.2160p.UHD.BluRay.REMUX.HDR.DV.HEVC.Atmos-TRiToN-AsRequested",
		"The.Lord.of.the.Rings.The.Two.Towers.2002.EXTENDED.4K.HDR.DV.2160p.BDRemux.Ita.Eng.x265-NAHOM",
		"The.Lord.of.the.Rings.The.Two.Towers.2002.THEATRICAL.4K.HDR.DV.2160p.BDRemux.Ita.Eng.x265-NAHOM",
		"The.Lord.of.the.Rings.The.Two.Towers.2002.UHD.BluRay.2160p.TrueHD.Atmos.7.1.DV.HEVC.REMUX-FraMeSToR",
		"The.Lord.of.the.Rings.The.Two.Towers.2002.THEATRICAL.4K.HDR.2160p.BDRemux.Ita.Eng.x265-NAHOM",
		"The.Lord.of.the.Rings.The.Two.Towers.2002.Extended.UHD.BluRay.2160p.TrueHD.Atmos.7.1.HEVC.REMUX-FraMeSToR-AsRequested",
		"The Lord of the Rings The Two Towers 2002-Remastered Theatrical Edition-1080p BluRay REMUX AVC TrueHD Atmos 7.1-ARTiCUN0",
		"The.Lord.of.the.Rings.The.Two.Towers.2002.Remastered.Extended.Edition.1080p.BluRay.REMUX.AVC.TrueHD.Atmos.7.1-ARTiCUN0",
		"The.Lord.of.the.Rings.The.Two.Towers.2002.Extended.Remaster.BluRay.1080p.TrueHD.Atmos.7.1.AVC.REMUX-FraMeSToR",
		"The.Lord.of.the.Rings.The.Two.Towers.2002.Theatrical.PROPER.BluRay.1080p.TrueHD.Atmos.7.1.VC-1.HYBRID.REMUX-FraMeSToR",
		"The.Lord.of.the.Rings.The.Two.Towers.2002.Theatrical.Cut.BluRay.1080p.DTS-HD.MA.6.1.VC-1.REMUX-FraMeSToR-AsRequested",
		"The.Lord.of.the.Rings.The.Two.Towers.2002.Extended.Edition.2160p.UHD.BluRay.TrueHD7.1.Atmos.DV.HDR.x265-HiDt",
		"The Lord of the Rings The Two Towers 2002 Extended Edition 2160p UHD BluRay TrueHD 7.1 Atmos DV HDR x265-HiDt",
		"The.Lord.Of.The.Rings.The.Two.Towers.2002.EXTENDED.NORDiC.2160p.DV.HDR.UHD-BluRay.x265.TrueHD.Atmos.7.1-SAXWIO",
		"The.Lord.of.the.Rings.The.Two.Towers.2002.Extended.Edition.2160p.UHD.BluRay.TrueHD.7.1.Atmos.DV.HDR.x265-HiDt",
		"The.Lord.of.the.Rings.The.Two.Towers.2002.Extended.Cut.REPACK.UHD.BluRay.2160p.DDP7.1.DV.HDR.x265-BHDStudio",
	}
	releases := append(slices.Clone(wrong), primary, theatrical, backup)
	for i, name := range otherNames {
		releases = append(releases, rel("two-towers-"+strconv.Itoa(i), name, 16000))
	}
	idx := &fakeIndexer{releases: releases}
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
	if slices.ContainsFunc(alts, isWrong) || !slices.ContainsFunc(alts, func(r core.Release) bool { return r.ID == "backup" }) {
		t.Fatalf("alternate list = %+v, want the theatrical backup and no Ring releases", alts)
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

func TestMovieTitleVerdictMigrationIgnoresLegacyMovieAliases(t *testing.T) {
	ctx := t.Context()
	now := time.Now()
	expires := now.Add(time.Hour)
	db, err := store.OpenMemory(store.WithMigrationCeiling(ctx, map[string]int{"resolver": 27}))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	_, err = db.ExecContext(ctx, `INSERT INTO resolver_release_titles
		(media_type, language, normalized_title, tmdb_id, updated_at, expires_at)
		VALUES ('movie', 'en-US', 'ring', 121, ?, ?), ('show', 'en-US', 'simpsons', 456, ?, ?)`,
		now.Unix(), expires.Unix(), now.Unix(), expires.Unix())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	legacy := releaseTitleKey{kind: core.TypeMovie, language: "en-US", title: "ring"}
	show := releaseTitleKey{kind: core.TypeShow, language: "en-US", title: "simpsons"}
	svc := New(nil, nil, db, testCfg(), Options{})
	defer svc.Close()
	if ids, ok := svc.cachedReleaseTitle(legacy); ok {
		t.Fatalf("legacy movie verdict loaded: %+v", ids)
	}
	if ids, ok := svc.cachedReleaseTitle(show); !ok || ids.TMDB != 456 {
		t.Fatalf("existing show verdict = %+v, present %v", ids, ok)
	}
	// A verified verdict can replace the ignored entry and survive a restart.
	if err := svc.saveReleaseTitleDB(ctx, legacy, core.IDs{TMDB: 565}, now, expires); err != nil {
		t.Fatal(err)
	}
	var movieVerified bool
	if err := db.QueryRowContext(ctx, `SELECT movie_name_verified FROM resolver_release_titles
		WHERE media_type=? AND language=? AND normalized_title=?`,
		string(legacy.kind), legacy.language, legacy.title).Scan(&movieVerified); err != nil {
		t.Fatal(err)
	}
	if !movieVerified {
		t.Fatal("replacement movie verdict was not marked verified")
	}
	reopened := New(nil, nil, db, testCfg(), Options{})
	defer reopened.Close()
	if ids, ok := reopened.cachedReleaseTitle(legacy); !ok || ids.TMDB != 565 {
		t.Fatalf("verified movie verdict = %+v, present %v", ids, ok)
	}
}
