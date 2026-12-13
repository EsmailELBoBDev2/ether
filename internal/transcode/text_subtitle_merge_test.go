package transcode

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/subtitles"
)

func TestHLSTextFragmentPreservesRepeatedEvents(t *testing.T) {
	// The same words in separate source events retain their own intervals.
	m := newTestManager(t, newFakeRunner(), config.Transcode{})
	repeated := []subtitles.Cue{
		{Start: 0, End: time.Second, Text: "Shinzou wo sasageyo"},
		{Start: time.Second, End: 2 * time.Second, Text: "Shinzou wo sasageyo"},
	}
	for _, tc := range []struct {
		codec string
		cues  int
	}{{"ass", 2}, {"ssa", 2}, {"subrip", 2}, {"webvtt", 2}} {
		s := &Session{m: m, segDur: 4 * time.Second, sessionDelivery: sessionDelivery{done: []map[int]bool{{0: true}}, changed: make(chan struct{})}}
		s.textSubtitleSource, s.textSubtitleStreams = "release-"+tc.codec, []int{3}
		s.info = core.MediaInfo{Size: 1 << 30, Duration: time.Hour, Streams: []core.StreamInfo{{Index: 3, Type: "subtitle", Codec: tc.codec}}}
		if err := persistTextCuesFile(s.textSubtitleDir(3), 0, repeated); err != nil {
			t.Fatal(err)
		}
		rec := httptest.NewRecorder()
		s.ServeTextSubtitleSegment(rec, httptest.NewRequest(http.MethodGet, "/00000.vtt", nil), 3, 0)
		if got := strings.Count(rec.Body.String(), "-->"); rec.Code != http.StatusOK || got != tc.cues {
			t.Errorf("%s fragment: %d with %d cues, want %d:\n%s", tc.codec, rec.Code, got, tc.cues, rec.Body.String())
		}
	}
}
