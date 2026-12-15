package playback

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/releaseparse"
)

func TestPlexAudioEvidenceForPermafrost(t *testing.T) {
	for _, tc := range []struct {
		name  string
		probe core.MediaInfo
		want  core.AudioEvidence
	}{
		{name: "Permafrost.2026.iTA-SWE.WEBDL.2160p.HEVC.HDR.x265-CYBER", want: core.AudioNameMismatch},
		{name: "Permafrost.2026.1080p.NF.WEB-DL.DDP5.1.Atmos.H.264.DUAL-BiOMA", want: core.AudioDualOther},
		{name: "Permafrost.2026.1080p.NF.WEB-DL.MULTi.DDP5.1.H.264-THD", want: core.AudioUnknown},
		{name: "Permafrost.2026.1080p.NF.WEB-DL.H.264-GRP", want: core.AudioUnknown},
		{name: "Permafrost.2026.1080p.NF.WEB-DL.VOSTFR.H.264-GRP", want: core.AudioNameMismatch},
		{
			name:  "Permafrost.2026.1080p.NF.WEB-DL.MULTi.H.264-GRP",
			probe: core.MediaInfo{Streams: []core.StreamInfo{{Type: "audio", Language: "swe"}}},
			want:  core.AudioProbeMismatch,
		},
		{
			name:  "Permafrost.2026.iTA-SWE.WEBDL.2160p.HEVC.HDR.x265-CYBER",
			probe: core.MediaInfo{Streams: []core.StreamInfo{{Type: "audio", Language: "eng"}}},
			want:  core.AudioConfirmed,
		},
	} {
		if got := plexAudioEvidence(core.Release{Name: tc.name}, tc.probe, []string{"en"}, "sv", false); got != tc.want {
			t.Errorf("%s, streams %v: evidence = %v, want %v", tc.name, tc.probe.Streams, got, tc.want)
		}
	}
	if got := plexAudioEvidence(core.Release{Name: "Permafrost.2026.iTA-SWE.WEBDL.2160p.HEVC.HDR.x265-CYBER"},
		core.MediaInfo{}, []string{"sv"}, "sv", true); got != core.AudioNamed {
		t.Errorf("original Swedish evidence = %v, want AudioNamed", got)
	}
}

func TestPlexAudioMismatchUsesRankedTorrentAlternate(t *testing.T) {
	first := mkv("first", 20<<20, time.Minute)
	first.AudioLanguages = []string{"swe"}
	second := mkv("second", 20<<20, time.Minute)
	second.AudioLanguages = []string{"swe", "eng"}
	h := newHarness(t, []*fakeRelease{first, second}, []string{"first", "second"}, func(h *harness, _ *Options) {
		h.cfg.Resolver.SourcePreference = "usenet"
		h.catalog.titles[movieKey].Language = "sv"
	})
	for i := range h.resolver.candidates {
		h.resolver.candidates[i].Protocol = core.ProtocolTorrent
	}
	h.m.deps.SelectProfile = func(core.ClientCaps, *core.User, string) core.QualityProfile {
		return core.QualityProfile{MaxHeight: 2160}
	}
	h.m.deps.FetchNZB = func(_ context.Context, rel core.Release) ([]byte, error) {
		return []byte("nzb-" + rel.ID), nil
	}
	caps := defaultCaps("tv")
	caps.Protocol, caps.Product = "plex", "Plex for Android (TV)"
	viewer := &core.User{ID: owner.ID, IsOwner: true, AudioLanguages: []string{"en"}}
	ps, err := h.m.PrepareSurface(core.WithExplicitPlay(t.Context()), viewer, movieKey, caps, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if got := ps.Resolution.Release.ID; got != "second" {
		t.Errorf("release = %q, want the alternate with English audio", got)
	}
	h.resolver.mu.Lock()
	calls := h.resolver.calls
	h.resolver.mu.Unlock()
	if calls != 1 {
		t.Errorf("resolves = %d, want 1", calls)
	}
}

func englishRequiredProfile() core.QualityProfile {
	return core.QualityProfile{
		Name:      "English Dub Only",
		MaxHeight: 1080,
		MinHeight: 720,
		ReleaseRules: []core.ReleaseRule{{
			ID:         "eng-only",
			Name:       "English audio",
			Action:     "require",
			Conditions: []core.ReleaseCondition{{Field: "language", Operator: "equals", Value: "en"}},
		}},
	}
}

func TestOpenInitialVerifiesUnknownAudioAndKeepsPlayableFallback(t *testing.T) {
	jpnOnly := mkv("jpn-untagged", 10_000, time.Minute)
	jpnOnly.AudioLanguages = []string{"jpn"}

	dualEng := mkv("dual-eng", 10_000, time.Minute)
	dualEng.AudioLanguages = []string{"jpn", "eng"}

	h := newHarness(t, []*fakeRelease{jpnOnly, dualEng}, []string{"jpn-untagged", "dual-eng"})
	h.catalog.titles[movieKey].Language = "ja"
	profile := englishRequiredProfile()
	h.m.deps.SelectProfile = func(core.ClientCaps, *core.User, string) core.QualityProfile { return profile }
	h.resolver.candidates = []core.Release{
		{ID: "jpn-untagged", Name: "[SubsPlease] One Piece - 001 (1080p).mkv", Info: releaseparse.Parse("[SubsPlease] One Piece - 001 (1080p).mkv")},
		{ID: "dual-eng", Name: "[Group] One Piece - 001 [Dual Audio].mkv", Info: releaseparse.Parse("[Group] One Piece - 001 [Dual Audio].mkv")},
	}

	ps := h.prepare(owner, movieKey, "c1")
	if ps.Resolution.Release.ID != "dual-eng" {
		t.Fatalf("Prepare selected %s, want dual-eng after rejecting Japanese-only probe", ps.Resolution.Release.ID)
	}
	h.m.Stop(ps.ID)

	// A playable original remains available when neither release has English.
	jpnSpa := mkv("dual-spa", 10_000, time.Minute)
	jpnSpa.AudioLanguages = []string{"jpn", "spa"}
	h2 := newHarness(t, []*fakeRelease{jpnOnly, jpnSpa}, []string{"jpn-untagged", "dual-spa"})
	h2.catalog.titles[movieKey].Language = "ja"
	h2.m.deps.SelectProfile = func(core.ClientCaps, *core.User, string) core.QualityProfile { return profile }
	h2.resolver.candidates = []core.Release{
		{ID: "jpn-untagged", Name: "[SubsPlease] One Piece - 001 (1080p).mkv", Info: releaseparse.Parse("[SubsPlease] One Piece - 001 (1080p).mkv")},
		{ID: "dual-spa", Name: "[Group] One Piece - 001 [Dual Audio].mkv", Info: releaseparse.Parse("[Group] One Piece - 001 [Dual Audio].mkv")},
	}

	fallback := h2.prepare(owner, movieKey, "c2")
	if fallback.Resolution.Release.ID != "jpn-untagged" || fallback.AudioFallback == nil {
		t.Fatalf("Prepare selected %s without the expected original-audio fallback", fallback.Resolution.Release.ID)
	}
}

func TestOpenInitialBoundsLanguageSearchWithUnverifiedCandidates(t *testing.T) {
	var fakes []*fakeRelease
	var ids []string
	var cands []core.Release
	for i := 1; i <= 6; i++ {
		id := fmt.Sprintf("u%d", i)
		fr := mkv(id, 10_000, time.Minute)
		if i <= 4 {
			fr.AudioLanguages = []string{"jpn"}
		} else {
			fr.AudioLanguages = []string{"jpn", "eng"}
		}
		fakes = append(fakes, fr)
		ids = append(ids, id)
		name := fmt.Sprintf("[Group%d] One Piece - 001 [Dual Audio].mkv", i)
		cands = append(cands, core.Release{ID: id, Name: name, Info: releaseparse.Parse(name)})
	}

	h := newHarness(t, fakes, ids)
	h.m.opts.MaxAttempts = 8
	h.catalog.titles[movieKey].Language = "ja"
	profile := englishRequiredProfile()
	h.m.deps.SelectProfile = func(core.ClientCaps, *core.User, string) core.QualityProfile { return profile }
	h.resolver.candidates = cands

	ps := h.prepare(owner, movieKey, "c1")
	if ps.Resolution.Release.ID != ids[0] || ps.AudioFallback == nil {
		t.Fatalf("Prepare selected %s without the expected original-audio fallback", ps.Resolution.Release.ID)
	}
	if got := h.engine.openCount(); got > 3 {
		t.Fatalf("opened %d candidates, want at most 3", got)
	}
}
