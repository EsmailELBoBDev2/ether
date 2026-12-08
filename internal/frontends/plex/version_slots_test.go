package plex

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/braedonsaunders/ether/internal/core"
)

// This provider describes settings independently of its discovery cache.
// The Plex layer must project the supplied identities, not infer a count.
type configuredFakeVariants struct {
	*fakeVariantResolver
	plan []core.ReleaseVariant
}

func (v *configuredFakeVariants) VersionSlots(_ context.Context, req core.ResolveRequest, max int, labels bool) ([]core.ReleaseVariant, error) {
	out := append([]core.ReleaseVariant(nil), v.plan...)
	if labels {
		for i := range out {
			out[i].Label = fmt.Sprintf("Known release %d", i)
		}
	}
	return out, nil
}
func configuredVariantFixture(t *testing.T) (*variantFixture, *fakeVariantPlayback, *fakeVariantResolver) {
	f, p := newVariantPlaybackFixture(t)
	src := f.resolver
	plan := append([]core.ReleaseVariant(nil), testVariantLists()[fightClub.Key]...)
	f.srv.setVariants(&configuredFakeVariants{fakeVariantResolver: src, plan: plan})
	return f, p, src
}

type cachedAutoProbePlayback struct {
	*fakeVariantPlayback
	release string
	info    core.MediaInfo
}

func (p *cachedAutoProbePlayback) WithCachedVariantInfo(_ context.Context, _ *core.User, _ *core.Title, variants []core.ReleaseVariant) []core.ReleaseVariant {
	out := append([]core.ReleaseVariant(nil), variants...)
	for i := range out {
		if out[i].Release.ID == p.release {
			out[i].Info = p.info
		}
	}
	return out
}

func TestConfiguredAutoDetailUsesProbedReleaseWhilePickedSlotPlays(t *testing.T) {
	for _, source := range []string{"same playing release", "separately cached release"} {
		t.Run(source, func(t *testing.T) {
			pb := &fakeVariantPlayback{fakePlayback: newFakePlayback(sampleInfo)}
			pb.variantProtocol = core.ProtocolHTTP
			pb.info = issue624ProbedDualAudio("jpn")
			pb.info.Streams[1].Codec, pb.info.Streams[2].Codec = "flac", "flac"
			cached := &cachedAutoProbePlayback{fakeVariantPlayback: pb}
			f := newVariantFixture(t, cached)
			config := &configuredFakeVariants{fakeVariantResolver: f.resolver, plan: testVariantLists()[fightClub.Key]}
			f.srv.setVariants(config)
			config.plan[0].Info = issue624PlaceholderInfo()
			config.plan[0].Info.Streams[0].Width, config.plan[0].Info.Streams[0].Height = 3840, 2160
			if source == "same playing release" {
				config.plan[0].Release = config.plan[1].Release
			}
			headers := []string{"X-Plex-Product", "Plex Web"}
			path := "/library/metadata/" + fightClub.Key.String()
			before := mediaBlock(f.get(t, path, headers...).Body.String(), "Known release 0")
			if len(audioTags(before)) != 1 || !strings.Contains(before, `height="2160"`) {
				t.Fatalf("cold Auto should have the 4K placeholder: %s", before)
			}
			decision := f.get(t, "/video/:/transcode/universal/decision?path="+path+
				"&mediaIndex=1&session=picked&directPlay=1&directStream=1&protocol=hls", headers...)
			if decision.Code != 200 || !strings.Contains(decision.Body.String(), `decision="directplay"`) {
				t.Fatalf("picked version: %d %s", decision.Code, decision.Body.String())
			}
			if source == "separately cached release" {
				cached.release, cached.info = config.plan[0].Release.ID, pb.info
			}
			body := f.get(t, path, headers...).Body.String()
			_, auto, _ := strings.Cut(body, "<Media ")
			auto, _, _ = strings.Cut(auto, "</Media>")
			tracks := audioTags(auto)
			english := audioByLang(tracks, "eng")
			if !strings.Contains(auto, `height="1080"`) || len(tracks) != 2 ||
				streamAttr(english, "codec") != "flac" || streamAttr(english, "selected") != "1" {
				t.Fatalf("warm Auto should show 1080p and both real tracks with English selected: %s", auto)
			}
		})
	}

	t.Run("stable IDs beat stale positions with higher slots", func(t *testing.T) {
		f, pb, resolver := configuredVariantFixture(t)
		plan := testVariantLists()[fightClub.Key]
		plan[1].AboveProfileLimit = true
		plan[1].ID = core.VersionSelectorPrefix + "eyJrIjoidGllciIsImgiOjIxNjAsInMiOiJyZW11eCJ9"
		plan[2] = mkVariant("rel-1080-remux", "1080p Remux", "", false, 1080, "h264", "eac3", false, 9000)
		plan[2].ID = core.VersionSelectorPrefix + "eyJrIjoidGllciIsImgiOjEwODAsInMiOiJyZW11eCJ9"
		f.srv.setVariants(&configuredFakeVariants{fakeVariantResolver: resolver, plan: plan})
		path := "/library/metadata/" + fightClub.Key.String()
		headers := []string{"X-Plex-Product", "Plex for Apple TV", "Accept", "application/json"}
		media := configuredResponseMedia(t, f.get(t, path, headers...), fightClub.Key)
		if len(media) != 3 {
			t.Fatalf("expected Auto and two picks, got %+v", media)
		}
		if !media[0].Selected || media[1].Height != 0 || media[1].ID == media[0].ID || media[1].Part[0].Key == "" {
			t.Fatalf("expected Auto selected and the higher offer selectable without advertising its file facts: %+v", media)
		}
		base := "/video/:/transcode/universal/decision?path=" + path + "&mediaIndex=1"
		rec := f.get(t, base+"&session=auto&mediaID="+fmt.Sprint(media[0].ID), headers...)
		if rec.Code != http.StatusOK || pb.prepared != 1 || len(pb.variantCalls) != 0 {
			t.Fatalf("Auto opened a pick: HTTP %d, exact opens %v", rec.Code, pb.variantCalls)
		}
		rec = f.get(t, base+"&session=remux&key="+url.QueryEscape(media[2].Part[0].Key), headers...)
		if rec.Code != http.StatusOK || len(pb.variantCalls) != 1 || pb.variantCalls[0] != "rel-1080-remux" {
			t.Fatalf("1080p pick: HTTP %d, exact opens %v", rec.Code, pb.variantCalls)
		}
		start := httptest.NewRequest(http.MethodGet, strings.Replace(base, "/decision?", "/start.m3u8?", 1)+"&session=remux", nil)
		pr := &Request{User: &ownerUser, ClientID: "client-1"}
		play, err := f.srv.parsePlayRequest(start.WithContext(withRequest(start.Context(), pr)))
		if err != nil || play.partReleaseID != plan[2].ID {
			t.Fatalf("start with the same stale position: selector %q, error %v", play.partReleaseID, err)
		}
		rec = f.get(t, base+"&session=uhd&mediaID="+fmt.Sprint(media[1].ID), headers...)
		if rec.Code != http.StatusOK || len(pb.variantCalls) != 2 || pb.variantCalls[1] != plan[1].Release.ID {
			t.Fatalf("4K pick: HTTP %d, exact opens %v", rec.Code, pb.variantCalls)
		}
	})

}

func configuredResponseMedia(t *testing.T, r *httptest.ResponseRecorder, key core.RatingKey) []wireMedia {
	t.Helper()
	if r.Code != 200 {
		t.Fatalf("HTTP %d: %s", r.Code, r.Body.String())
	}
	var root any
	if e := json.Unmarshal(r.Body.Bytes(), &root); e != nil {
		t.Fatal(e)
	}
	var out []wireMedia
	var visit func(any)
	visit = func(x any) {
		switch v := x.(type) {
		case map[string]any:
			if v["ratingKey"] == key.String() {
				b, _ := json.Marshal(v["Media"])
				if e := json.Unmarshal(b, &out); e != nil {
					t.Fatal(e)
				}
				return
			}
			for _, child := range v {
				visit(child)
			}
		case []any:
			for _, child := range v {
				visit(child)
			}
		}
	}
	visit(root)
	if len(out) == 0 {
		t.Fatal("no playable Media")
	}
	return out
}
