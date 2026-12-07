package resolver

import (
	"context"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/releaseparse"
)

func TestEpisodeRejectsSameNamedRebootAndUsesSeriesYear(t *testing.T) {
	title := &core.Title{Key: core.EpisodeKey(100, 2, 2), Type: core.TypeEpisode, Title: "Stone and Sky", ShowKey: core.ShowKey(100), ShowTitle: "Space Pilot", ShowYear: 2005, Year: 2006, Season: 2, Episode: 2, Runtime: 45 * time.Minute}
	wrong := rel("reboot", "Space.Pilot.2023.S02E02.1080p.WEB.H264-GRP", 2000)
	wrong.Grabs = 10000
	right := rel("original", "Space.Pilot.2005.S02E02.1080p.WEB.H264-GRP", 2000)
	for _, r := range []core.Release{right, rel("no-year", "Space.Pilot.S02E02.1080p.WEB.H264-GRP", 2000)} {
		idx := &fakeIndexer{releases: []core.Release{wrong, rel("unnamed-reboot", "Space.Pilot.S02E02.Light.1080p.WEB.H264-GRP", 2000), r}}
		svc := New(idx, fakeHealth{}, nil, testCfg(), Options{
			EpisodeIdentity: func(context.Context, core.RatingKey, core.EpisodeOrder, int, int, []string) (core.EpisodeIdentity, error) {
				return core.EpisodeIdentity{OtherShows: map[string][]core.EpisodeNamesake{
					"Space Pilot": {{Year: 2023, EpisodeTitle: "Light"}},
				}}, nil
			},
		})
		got, err := svc.Resolve(context.Background(), core.ResolveRequest{Title: title, Client: webCaps()})
		if err != nil || got.Release.ID != r.ID {
			t.Fatalf("selected a reboot for the original: %+v %v", got, err)
		}
		if search := searchRequestFor(title); search.Year != 2005 {
			t.Fatalf("search used episode year %d instead of series year", search.Year)
		}
	}
}

func TestTorrentTargetCarriesSeriesAndEpisodeIdentity(t *testing.T) {
	req := core.SearchRequest{Type: core.TypeEpisode, Year: 2005, Season: 2, Episode: 2, EpisodeTitle: "Stone and Sky"}
	rel := core.Release{ID: "r", Protocol: core.ProtocolTorrent}
	for range 2 {
		rel = withTarget(rel, req)
		if rel.ID != "r" || rel.Target == nil || rel.Target.ShowYear != 2005 || rel.Target.EpisodeTitle != req.EpisodeTitle {
			t.Fatalf("lost target identity: %+v", rel.Target)
		}
	}
}

func TestCombinedSeriesSeasonIdentity(t *testing.T) {
	const japan = "James.May.Our.Man.in.Japan.S01E01.Go.2160p.AMZN.WEB-DL.HDR.DDP5.1.H.265-aKraa"
	const italy = "James.May.Our.Man.In.Italy.S01E01.2160p.AMZN.WEB-DL.DDP5.1.HDR.HEVC-FLUX"
	const umbrella = "James May: Our Man In..."
	order := core.EpisodeOrder{Source: core.MetadataTVDB, Kind: core.OrderAired}
	for _, tc := range []struct {
		name    string
		seasons map[int]string
		aliases []string
		right   string
	}{
		{"series aliases", map[int]string{1: "Our Man in Japan", 2: "Our Man in Italy"}, []string{"James May: Our Man in Japan", "James May: Our Man in Italy"}, japan},
		{"full season names without aliases", map[int]string{1: "Our Man in Japan", 2: "Our Man in Italy"}, nil, japan},
		{"short season names without aliases", map[int]string{1: "Japan", 2: "Italy"}, nil, japan},
		{"episode title on umbrella release", map[int]string{1: "Japan", 2: "Italy"}, nil, "James.May.Our.Man.In.S01E01.Go.2160p.AMZN.WEB-DL.HDR.DDP5.1.H.265-aKraa"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			title := &core.Title{
				Type: core.TypeEpisode, ShowKey: core.ShowKey(1), ShowTitle: umbrella, ShowYear: 2020,
				ShowIDs: core.IDs{TVDB: 360888}, Season: 1, Episode: 1, Title: "Go!",
				EpisodeOrder: order, ShowAlternativeTitles: tc.aliases,
			}
			cfg := testCfg()
			svc := New(&fakeIndexer{}, fakeHealth{}, nil, cfg, Options{
				EpisodeIdentity: func(_ context.Context, show core.RatingKey, gotOrder core.EpisodeOrder, season, episode int, _ []string) (core.EpisodeIdentity, error) {
					if show != title.ShowKey || gotOrder != order || season != 1 || episode != 1 {
						t.Fatalf("unexpected metadata lookup: %v %v S%dE%d", show, gotOrder, season, episode)
					}
					return core.EpisodeIdentity{Seasons: tc.seasons}, nil
				},
			})
			makeRelease := func(id, name string) core.Release {
				return core.Release{ID: id, Name: name, Info: releaseparse.Parse(name), Protocol: core.ProtocolUsenet}
			}
			caps := appleTVCaps()
			profile := SelectProfileForMedia(cfg.Quality, caps, nil, titleMedia(title))
			results := []core.Release{
				makeRelease("italy", italy),
				makeRelease("umbrella", "James.May.Our.Man.In.S01E01.2160p.AMZN.WEB-DL.HDR.DDP5.1.H.265-aKraa"),
				makeRelease("correct", tc.right),
			}
			results[0].TitleIDs = title.ShowIDs
			req := core.ResolveRequest{Title: title, Client: caps}
			trace := &Trace{}
			got, _, err := svc.rankCandidates(t.Context(), req, searchRequestFor(title), profile, results, trace, "")
			if err != nil || len(got) != 2 || got[0].rel.ID != "correct" || got[1].rel.ID != "umbrella" {
				t.Fatalf("expected correct release ahead of umbrella fallback, with Italy rejected: %v, trace=%+v", err, trace.Candidates)
			}
			if !trace.Candidates[0].Rejected || trace.Candidates[0].Reason != "release names another season" {
				t.Fatalf("Italy rejection = %+v", trace.Candidates[0])
			}
			if svc.RememberedReleaseAllowed(t.Context(), title, results[0]) {
				t.Fatal("remembered Italy release still eligible")
			}
		})
	}
}
