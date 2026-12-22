package plex

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend"
)

type preparedPlexSubtitles struct {
	testSubtitleCatalog
	selectByDefault bool
}

func (c preparedPlexSubtitles) ProjectSourceTracks(_ context.Context, req frontend.SourceTrackRequest) frontend.MediaInfo {
	if req.ReleaseID != "debrid-459" || req.Media.Estimated || req.Media.StreamListIncomplete {
		return req.Media
	}
	info := core.CloneMediaInfo(req.Media)
	track := core.StreamInfo{Type: "subtitle", Codec: "srt", Language: "nl", External: true, ExternalURL: core.PreparedSubtitleURLPrefix + "fixture",
		Default: c.selectByDefault && !req.RequestedAt.IsZero() && !req.SuppressAutomaticSelection}
	info.Streams = append(info.Streams, core.MergeSidecars(info.Streams, []core.StreamInfo{track})...)
	return info
}

func TestFirstPlayQueueAndDecisionOfferProviderSubtitle(t *testing.T) {
	for _, automaticallySelect := range []bool{true, false} {
		t.Run(map[bool]string{true: "selected", false: "listed only"}[automaticallySelect], func(t *testing.T) {
			info := core.MediaInfo{Container: "mkv", Duration: 120 * time.Minute, BitrateKbps: 9000, Streams: []core.StreamInfo{
				{Index: 0, Type: "video", Codec: "h264", Width: 1920, Height: 1080},
				{Index: 1, Type: "audio", Codec: "aac", Channels: 2, Language: "en", Default: true},
				{Index: 2, Type: "audio", Codec: "aac", Channels: 2, Language: "fr"},
				{Index: 3, Type: "subtitle", Codec: "subrip", Language: "en", Default: true},
			}}
			f, _, prefs := newIssue459Fixture(t, info, "nl")
			rules := frontend.PlaybackPreferenceRules{SubtitleMode: "always", SubtitleLanguages: []string{"nl"}, AudioLanguages: []string{"fr"}}
			if err := prefs.PutRules(t.Context(), ownerUser.ID, rules); err != nil {
				t.Fatal(err)
			}
			f.srv.setSubtitles(preparedPlexSubtitles{testSubtitleCatalog: testSubtitleCatalog{src: newFakeSubtitles()}, selectByDefault: automaticallySelect})
			f.srv.setVariants(&listSlotVariants{byKey: map[core.RatingKey][]core.ReleaseVariant{
				fightClub.Key: {{ID: core.KindAutoVersionID, Auto: true, Release: f.playback.resolution.Release, Info: info}},
			}})
			headers := []string{"X-Plex-Product", "Plex for Android (TV)", "X-Plex-Platform", "Android",
				"X-Plex-Client-Identifier", "first-tracks", "X-Plex-Session-Identifier", "play-first-tracks", "X-Plex-Client-Profile-Extra", androidMKVProfile}
			path := "/library/metadata/" + fightClub.Key.String()
			uri := url.QueryEscape("server://" + f.srv.identity().MachineIdentifier + "/com.plexapp.plugins.library" + path)
			queue := f.request(t, http.MethodPost, "/playQueues?type=video&uri="+uri, headerMap(headers...))
			decision := f.get(t, "/video/:/transcode/universal/decision?path="+path+"&directPlay=1&directStream=1&hasMDE=1&subtitles=none&session=first-tracks", headers...)
			for _, response := range []struct {
				name, body string
				status     int
			}{{"queue", queue.Body.String(), queue.Code}, {"decision", decision.Body.String(), decision.Code}} {
				if response.status != http.StatusOK {
					t.Fatalf("%s status=%d: %s", response.name, response.status, response.body)
				}
				var dutch string
				for _, tag := range subtitleTags(response.body) {
					if streamAttr(tag, "languageCode") == "nld" || streamAttr(tag, "languageCode") == "dut" {
						dutch = tag
					}
				}
				if dutch == "" || !strings.Contains(dutch, `key="/library/streams/`) || strings.Contains(dutch, `selected="1"`) != automaticallySelect {
					t.Fatalf("%s provider track: %q; tracks: %v", response.name, dutch, subtitleTags(response.body))
				}
				if automaticallySelect && selectedTag(subtitleTags(response.body)) != dutch {
					t.Fatalf("%s selected another subtitle", response.name)
				}
				for _, tag := range streamTagRe.FindAllString(response.body, -1) {
					if streamAttr(tag, "streamType") == "2" && streamAttr(tag, "selected") == "1" && streamAttr(tag, "languageCode") != "fra" {
						t.Fatalf("%s selected wrong audio: %s", response.name, tag)
					}
				}
			}
			if strings.Contains(decision.Body.String(), `decision="burn"`) {
				t.Fatal("provider subtitle changed the video delivery")
			}
		})
	}
}
