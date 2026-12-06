package resolver

import (
	"testing"

	"github.com/braedonsaunders/ether/internal/core"
)

// PreferLocalFiles plays a granted local file before any fetched release,
// even when the local copy is below the profile's preferred quality.
func TestPreferLocalFilesRanksGrantedFileFirst(t *testing.T) {
	local := rel("local", "The.Signal.1999.480p.WEB-DL.AAC2.0.H264-GRP.mkv", 900)
	local.Protocol = "direct"
	local.GUID = "plugin:tv.ether.examples.local-folders:file:/media/library/The Signal (1999)/The.Signal.1999.480p.WEB-DL.AAC2.0.H264-GRP.mkv"
	local.IndexerID = "plugin:tv.ether.examples.local-folders"
	lazy := rel("lazy", "The.Signal.1999.480p.WEB-DL.AAC2.0.H264-GRP.mkv", 900)
	lazy.Protocol = "direct"
	lazy.GUID = "plugin:tv.ether.examples.local-folders:lazy:abc"
	remote := rel("remote", "The.Signal.1999.1080p.WEB-DL.FRENCH.AAC2.0.H264-GRP", 6000)

	for _, prefer := range []bool{false, true} {
		cfg := testCfg()
		cfg.Resolver.PreferLocalFiles = prefer
		s := New(&fakeIndexer{}, fakeHealth{}, nil, cfg, Options{})
		req := core.ResolveRequest{Title: matrixTitle(), Client: webCaps()}
		profile := s.ProfileFor(webCaps(), nil)
		profile.MinHeight = 720
		profile.Language = "fr"
		profile.AudioLanguageMode = core.AudioLanguageModeRequired
		releases := []core.Release{withParsed(remote), withParsed(lazy), withParsed(local)}
		cands, _, err := s.rankCandidates(t.Context(), req, searchRequestFor(req.Title), profile, releases, nil, "")
		s.Close()
		if err != nil || len(cands) != 3 {
			t.Fatalf("prefer=%t: cands=%d err=%v", prefer, len(cands), err)
		}
		want := "remote"
		if prefer {
			want = "local"
		}
		if got := cands[0].rel.ID; got != want {
			t.Fatalf("prefer=%t: first=%s, want %s", prefer, got, want)
		}
		if prefer && (cands[0].fallback || !cands[0].audioUnverified) {
			t.Fatalf("local file should bypass the quality floor while retaining audio verification: %+v", cands[0])
		}
		if primary, _ := splitDowngrades(cands, 1080); prefer && primary[0].rel.ID != "local" {
			t.Fatal("resolution fallback delayed the preferred local file")
		}
		if prefer && acceptableVariantAudio(cands)[0].rel.ID != "local" {
			t.Fatal("the Auto version slot dropped the local file")
		}
		if prefer && cands[1].rel.ID != "remote" {
			t.Fatalf("a lazy plugin stream is not a local file: second=%s", cands[1].rel.ID)
		}
	}
}

func TestPreferLocalFilesRespectsPolicyAndConfirmedAudio(t *testing.T) {
	for _, tc := range []struct {
		name           string
		policyFallback bool
	}{
		{name: "untagged policy fallback", policyFallback: true},
		{name: "confirmed wrong audio"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := testCfg()
			cfg.Resolver.PreferLocalFiles = true
			s := New(&fakeIndexer{}, fakeHealth{}, nil, cfg, Options{})
			t.Cleanup(func() { _ = s.Close() })
			local := signalRelease("local", "FALLBACK", "french")
			local.Protocol = "direct"
			local.GUID = "plugin:tv.ether.examples.local-folders:file:/media/movie.mkv"
			local.Info.Height = 480
			remote := signalRelease("remote", "PRIMARY", "french")
			req := core.ResolveRequest{Title: matrixTitle(), Client: webCaps()}
			profile := s.ProfileFor(webCaps(), nil)
			profile.MinHeight = 720
			profile.Language = "fr"
			if tc.policyFallback {
				local.Info.Languages = nil
				profile.AudioLanguageMode = core.AudioLanguageModeRequired
				profile.ReleaseRules = groupPolicy()
			} else {
				profile.AudioLanguageMode = core.AudioLanguageModePreferred
				s.SetProbedMedia(func(r core.Release) (core.MediaInfo, bool) {
					return core.MediaInfo{Streams: []core.StreamInfo{{Type: "audio", Language: "ja"}}}, r.ID == local.ID
				})
			}
			cands, _, err := s.rankCandidates(t.Context(), req, searchRequestFor(req.Title), profile, []core.Release{local, remote}, nil, "")
			if err != nil || len(cands) != 2 {
				t.Fatalf("want both candidates, got %d and %v", len(cands), err)
			}
			if cands[0].rel.ID != remote.ID || cands[1].localFirst || cands[1].fallback {
				t.Fatalf("want remote first with local still eligible below minimum resolution, got %+v", cands)
			}
			if tc.policyFallback && (!cands[1].audioUnverified || cands[1].policy.Fallback == 0) {
				t.Fatal("local candidate did not exercise unverified audio and a policy fallback")
			}
			if !tc.policyFallback && (cands[1].langOK || cands[1].audioUnverified) {
				t.Fatal("local candidate did not exercise confirmed wrong audio")
			}
		})
	}
}

func TestGrantedLocalFile(t *testing.T) {
	for guid, want := range map[string]bool{
		"plugin:tv.ether.examples.local-folders:file:/media/a.mkv": true,
		"plugin:tv.ether.examples.local-folders:lazy:a":            false,
		"https://indexer.example/file:/a":                          false,
	} {
		if got := grantedLocalFile(core.Release{GUID: guid, Protocol: "direct"}); got != want {
			t.Errorf("%s: %t, want %t", guid, got, want)
		}
	}
	if grantedLocalFile(core.Release{GUID: "plugin:x:file:/a.mkv"}) {
		t.Error("a non-direct release is not a granted local file")
	}
}
