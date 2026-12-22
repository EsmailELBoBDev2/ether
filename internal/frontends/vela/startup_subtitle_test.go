package vela

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/frontend/kit/ids"
)

type velaStartupSubtitleSessions struct {
	sessionFake
	calls *[]string
	auto  bool
}

func (s velaStartupSubtitleSessions) StartPreferredSubtitle(_ context.Context, _ frontend.SessionAccess, id, rev string, requested time.Time) bool {
	if id != "session" || rev != "source" || requested.IsZero() {
		return false
	}
	*s.calls = append(*s.calls, "begin")
	return true
}

func (s velaStartupSubtitleSessions) PreferredSubtitleAtStart(_ context.Context, _ frontend.SessionAccess, id, rev string) (frontend.StreamInfo, bool) {
	*s.calls = append(*s.calls, "attach")
	return frontend.StreamInfo{Type: "subtitle", Index: 3, Language: "nld", Codec: "srt", External: true, Default: s.auto}, id == "session" && rev == "source"
}

func TestVelaFirstPlanOffersProviderTrackWithoutChangingVideo(t *testing.T) {
	for _, tc := range []struct {
		name string
		auto bool
		want any
	}{
		{"automatic download", true, "3"},
		{"manual selection", false, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newDVHarness()
			var calls []string
			h.i.host.Sessions = velaStartupSubtitleSessions{calls: &calls, auto: tc.auto, sessionFake: sessionFake{
				PlanFunc: func(context.Context, frontend.PlanRequest) (frontend.PlayPlan, error) {
					return frontend.PlayPlan{
						ID: "plan", ETag: "source",
						Media: frontend.MediaInfo{Container: "mp4", Streams: []frontend.StreamInfo{
							{Type: "video", Index: 0, Codec: "h264"},
							{Type: "audio", Index: 1, Codec: "aac", Language: "eng"},
							{Type: "audio", Index: 2, Codec: "aac", Language: "nld"},
						}},
						Decision: frontend.Decision{
							Kind: frontend.DecisionDirectPlay, Reason: "original_runtime",
							VideoCopy: true, AudioCopy: true, AudioStream: 2, SubtitleStream: -1,
						},
					}, nil
				},
				OpenFunc: func(context.Context, frontend.OpenRequest) (frontend.Session, error) {
					calls = append(calls, "open")
					return frontend.Session{ID: "session"}, nil
				},
				StartStreamFunc: func(_ context.Context, _ frontend.SessionAccess, _ string, req frontend.StreamRequest) (string, error) {
					calls = append(calls, "start")
					if req.Format != frontend.StreamDirect || req.ReencodeVideo {
						t.Fatalf("provider track changed video delivery: %+v", req)
					}
					return "/sessions/media/session/grant/file.mp4", nil
				},
				SubtitleURLFunc: func(_ context.Context, _ frontend.SessionAccess, id string, index int, format string) (string, error) {
					if id != "session" || index != 3 || format != "vtt" {
						t.Fatalf("unexpected subtitle delivery for %s: %d %s", id, index, format)
					}
					return "/sessions/media/session/grant/subtitles/3.vtt", nil
				},
			}}
			w, got := h.post("/playback", object{
				"titleId": ids.RatingKeyGUID(core.MovieKey(1)), "positionSeconds": 0,
				"client": dvClient(nil, nil),
			})
			if w.Code != 200 || !slices.Equal(calls, []string{"open", "begin", "start", "attach"}) {
				t.Fatalf("playback: %d, calls %v, %s", w.Code, calls, w.Body)
			}
			tracks, _ := got["subtitleTracks"].([]any)
			if len(tracks) != 1 {
				t.Fatalf("initial subtitle inventory: %v", tracks)
			}
			track := tracks[0].(map[string]any)
			if track["id"] != "3" || track["language"] != "nld" || track["url"] != "/sessions/media/session/grant/subtitles/3.vtt" ||
				got["selectedSubtitleTrackId"] != tc.want || got["selectedAudioTrackId"] != "2" {
				t.Fatalf("startup track selection: %s", w.Body)
			}
		})
	}
}
