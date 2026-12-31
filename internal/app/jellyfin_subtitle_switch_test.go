package app

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/braedonsaunders/ether/internal/testutil/pgssub"
)

// Jellyfin Web leaves a burned-in picture track for a text one: it asks for a
// new stream, stops the old one and then asks the old stream's address for the
// words. The app talks to one server and the other converts.
func TestJellyfinKeepsItsWordsLeavingABurnedTrackOnTheOtherServersFilm(t *testing.T) {
	const seconds = 60
	dir := t.TempDir()
	text, pictures := filepath.Join(dir, "text.srt"), filepath.Join(dir, "pictures.sup")
	if err := os.WriteFile(text, []byte("1\n00:00:02,000 --> 00:00:04,000\nHello, citizen.\n\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pictures, pgssub.Bars([2]int{0, seconds}), 0o600); err != nil {
		t.Fatal(err)
	}
	f := newConvertedFilm(t, pairOptions{film: "color=black:size=1920x1080:rate=24", seconds: seconds, tracks: []string{text, pictures}})
	f.stop()
	ctx := t.Context()
	f.app.header.Set("Authorization", strings.Replace(f.app.header.Get("Authorization"), `Client="TV"`, `Client="Jellyfin Web"`, 1))
	// ask reads the whole answer of the server the app talks to.
	ask := func(method, path, body string) (int, string) {
		t.Helper()
		f.app.next = 0
		resp := f.app.request(ctx, method, path, body)
		defer resp.Body.Close()
		raw, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, string(raw)
	}
	read := func(method, path, body string) string {
		t.Helper()
		code, raw := ask(method, path, body)
		if code >= 300 {
			t.Fatalf("%s: %d %.300s", path, code, raw)
		}
		return raw
	}
	converting := func() (n int) {
		t.Helper()
		if err := f.a.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM placement_sessions WHERE retired=0`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	until(t, "the first conversion ends", func() bool { return converting() == 0 })

	type stream struct {
		Type, Codec string
		Index       int
	}
	type answer struct {
		PlaySessionID string
		MediaSources  []struct {
			TranscodingURL string
			MediaStreams   []stream
		}
	}
	playbackInfo := func(subtitle int) answer {
		t.Helper()
		var info answer
		raw := read(http.MethodPost, "/jellyfin/Items/"+f.guid+"/PlaybackInfo", fmt.Sprintf(`{"IsPlayback":true,"SubtitleStreamIndex":%d,"EnableDirectPlay":false,"EnableDirectStream":false,"EnableTranscoding":true,"DeviceProfile":{"MaxStreamingBitrate":3000000,"TranscodingProfiles":[{"Container":"ts","Type":"Video","VideoCodec":"h264","AudioCodec":"aac","Protocol":"hls","Context":"Streaming"}],"SubtitleProfiles":[{"Format":"vtt","Method":"External"},{"Format":"pgssub","Method":"Encode"}]}}`, subtitle))
		if err := json.Unmarshal([]byte(raw), &info); err != nil || len(info.MediaSources) == 0 {
			t.Fatalf("no plan: %s", raw)
		}
		return info
	}
	track := func(info answer, codec string) stream {
		t.Helper()
		for _, s := range info.MediaSources[0].MediaStreams {
			if s.Type == "Subtitle" && strings.EqualFold(s.Codec, codec) {
				return s
			}
		}
		t.Fatalf("no %s track: %+v", codec, info.MediaSources[0].MediaStreams)
		return stream{}
	}
	// start reads the master and media playlist, as the player does.
	start := func(info answer) {
		t.Helper()
		master := "/jellyfin" + info.MediaSources[0].TranscodingURL
		for line := range strings.SplitSeq(read(http.MethodGet, master, ""), "\n") {
			if line = strings.TrimSpace(line); line != "" && line[0] != '#' {
				path, _, _ := strings.Cut(master, "?")
				read(http.MethodGet, path[:strings.LastIndex(path, "/")+1]+line, "")
				return
			}
		}
		t.Fatal("the master lists nothing")
	}

	burned := playbackInfo(track(playbackInfo(-1), "pgs").Index)
	// The session's address of the text track, as the app's subtitle route
	// names it while the film plays with the picture track burned in.
	f.app.next = 0
	resp := f.app.request(ctx, http.MethodGet, fmt.Sprintf("/jellyfin/Videos/%s/%s/Subtitles/%d/Stream.js", f.guid, f.guid, track(burned, "subrip").Index), "")
	resp.Body.Close()
	address := resp.Request.URL.RequestURI()
	if !strings.HasPrefix(address, "/jellyfin/sessions/media/") || !strings.Contains(address, "/subtitles/") {
		t.Fatalf("no session address: %d %q", resp.StatusCode, address[:strings.LastIndex(address, "/")+1])
	}
	start(burned)
	var node string
	if err := f.a.db.QueryRowContext(ctx, `SELECT node FROM placement_sessions WHERE retired=0`).Scan(&node); err != nil || node != f.converter {
		t.Fatalf("converted by %q, not the other server (%v)", node, err)
	}
	read(http.MethodPost, "/jellyfin/Sessions/Playing", fmt.Sprintf(`{"ItemId":%q,"PlaySessionId":%q,"PlayMethod":"Transcode","PositionTicks":100000000,"CanSeek":true}`, f.guid, burned.PlaySessionID))
	if got := read(http.MethodGet, address, ""); !strings.Contains(got, "Hello, citizen.") {
		t.Fatalf("before the switch: %s", got)
	}

	plain := playbackInfo(-1)
	read(http.MethodDelete, "/jellyfin/Videos/ActiveEncodings?DeviceId=tv&PlaySessionId="+burned.PlaySessionID, "")
	start(plain)
	before := converting()
	if code, got := ask(http.MethodGet, address, ""); code != http.StatusOK || !strings.Contains(got, "Hello, citizen.") {
		t.Fatalf("the old address after the switch: %d %.200s", code, got)
	}
	if after := converting(); after > before {
		t.Fatalf("asking for words started a conversion: %d, then %d", before, after)
	}

	read(http.MethodPost, "/jellyfin/Sessions/Logout", "")
	if code, got := ask(http.MethodGet, address, ""); code != http.StatusNotFound || strings.Contains(got, "citizen") {
		t.Fatalf("the old address after sign-out: %d %.200s", code, got)
	}
}
