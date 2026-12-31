package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend/kit/ids"
	"github.com/braedonsaunders/ether/internal/identity"
	"github.com/braedonsaunders/ether/internal/testutil/pgssub"
)

// A viewer who lands in the middle of a burned-in subtitle's time sees it. The
// conversion that starts there used to begin past the packet that put a picture
// subtitle up, and that line was missing from the picture until the next one.
func TestBurnedSubtitleShowsWhereAViewerLandsInsideIt(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not installed")
	}
	dir := t.TempDir()
	ctx := t.Context()
	// Words on 9-14 and 30-35; a keyframe of the film falls inside each, at
	// 10.4 and 31.25. The one at 0 holds each track in place: FFmpeg moves an
	// input to start at its first packet.
	pgs := filepath.Join(dir, "pgs.sup")
	if err := os.WriteFile(pgs, pgssub.Bars([2]int{0, 1}, [2]int{9, 14}, [2]int{30, 35}), 0o600); err != nil {
		t.Fatal(err)
	}
	tracks, codecs := []string{pgs}, []string{"pgs", "vobsub", "dvbsub", "ass"}
	for codec, name := range map[string]string{"dvdsub": "vob.mks", "dvbsub": "dvb.mks"} {
		out := filepath.Join(dir, name)
		if log, err := exec.CommandContext(ctx, ffmpeg, "-v", "error", "-fix_sub_duration", "-i", pgs, "-c:s", codec, "-f", "matroska", out).CombinedOutput(); err != nil {
			t.Fatalf("%s: %v %s", codec, err, log)
		}
	}
	text := filepath.Join(dir, "text.ass")
	if err := os.WriteFile(text, []byte(`[Script Info]
ScriptType: v4.00+
PlayResX: 1920
PlayResY: 1080

[V4+ Styles]
Format: Name, Fontname, Fontsize, PrimaryColour, SecondaryColour, OutlineColour, BackColour, Bold, Italic, Underline, StrikeOut, ScaleX, ScaleY, Spacing, Angle, BorderStyle, Outline, Shadow, Alignment, MarginL, MarginR, MarginV, Encoding
Style: Default,Anton,220,&H00FFFFFF,&H00FFFFFF,&H00000000,&H00000000,0,0,0,0,100,100,0,0,1,0,0,2,10,10,60,1

[Events]
Format: Layer, Start, End, Style, Name, MarginL, MarginR, MarginV, Effect, Text
Dialogue: 0,0:00:00.00,0:00:01.00,Default,,0,0,0,,M
Dialogue: 0,0:00:09.00,0:00:14.00,Default,,0,0,0,,MMMMMMMMMMMM
Dialogue: 0,0:00:30.00,0:00:35.00,Default,,0,0,0,,MMMMMMMMMMMM
`), 0o600); err != nil {
		t.Fatal(err)
	}
	tracks = append(tracks, filepath.Join(dir, "vob.mks"), filepath.Join(dir, "dvb.mks"), text)
	// The test machine has no fonts of its own.
	font, err := filepath.Abs("../overlays/anton.ttf")
	if err != nil {
		t.Fatal(err)
	}
	pair := newServerPairWith(t, pairOptions{film: "color=black:size=960x540:rate=24", tracks: tracks, font: font, seconds: 48})
	door := pair.apps[0]
	grants, err := identity.NewGrants(door.db, door.users, time.Hour, nil)
	if err != nil {
		t.Fatal(err)
	}
	access, err := grants.Issue(ctx, pair.owner, nil, "jellyfin", core.Device{ID: "tv"})
	if err != nil {
		t.Fatal(err)
	}
	jellyfin := http.Header{"Authorization": {fmt.Sprintf(`MediaBrowser Client="Jellyfin Web", DeviceId="tv", Token=%q`, access)}}
	// Only a Plex app has text subtitles burned in.
	plex := http.Header{
		"X-Plex-Token": {"test-owner"}, "X-Plex-Client-Identifier": {"web"}, "X-Plex-Session-Identifier": {"web"},
		"X-Plex-Product": {"Plex Web"}, "X-Plex-Platform": {"Chrome"}, "Accept": {"application/json"},
	}
	app := &balancedApp{pair: pair, header: jellyfin}
	get := func(t *testing.T, method, path, body string) []byte {
		t.Helper()
		app.t, app.next = t, 0
		resp := app.request(ctx, method, path, body)
		defer resp.Body.Close()
		raw, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode >= 300 {
			t.Fatalf("%s: %d %v %.200s", path, resp.StatusCode, err, raw)
		}
		return raw
	}
	lines := func(t *testing.T, path string) (out []string) {
		t.Helper()
		base, err := url.Parse(path)
		if err != nil {
			t.Fatal(err)
		}
		for line := range strings.SplitSeq(string(get(t, http.MethodGet, path, "")), "\n") {
			if line = strings.TrimSpace(line); line != "" && line[0] != '#' {
				child, err := base.Parse(line)
				if err != nil {
					t.Fatal(err)
				}
				out = append(out, child.RequestURI())
			}
		}
		if len(out) == 0 {
			t.Fatalf("empty playlist %s", path)
		}
		return out
	}
	guid := ids.RatingKeyGUID(pair.title.Key)
	// As Jellyfin Web asks for the picture tracks.
	askJellyfin := func(t *testing.T, stream int) (master string, stop func()) {
		app.header = jellyfin
		raw := get(t, http.MethodPost, "/jellyfin/Items/"+guid+"/PlaybackInfo", fmt.Sprintf(`{"IsPlayback":true,"SubtitleStreamIndex":%d,"EnableDirectPlay":false,"EnableDirectStream":false,"EnableTranscoding":true,"DeviceProfile":{"MaxStreamingBitrate":3300000,"SubtitleProfiles":[{"Format":"pgssub","Method":"Encode"},{"Format":"dvdsub","Method":"Encode"},{"Format":"dvbsub","Method":"Encode"}],"TranscodingProfiles":[{"Container":"ts","Type":"Video","VideoCodec":"h264","AudioCodec":"aac","Protocol":"hls","Context":"Streaming"}]}}`, stream))
		var plan struct {
			PlaySessionID string `json:"PlaySessionId"`
			MediaSources  []struct{ TranscodingURL string }
		}
		if err := json.Unmarshal(raw, &plan); err != nil || len(plan.MediaSources) == 0 || plan.MediaSources[0].TranscodingURL == "" {
			t.Fatalf("no plan: %s", raw)
		}
		return "/jellyfin" + plan.MediaSources[0].TranscodingURL, func() {
			get(t, http.MethodDelete, "/jellyfin/Videos/ActiveEncodings?deviceId=tv&playSessionId="+url.QueryEscape(plan.PlaySessionID), "")
		}
	}
	askPlex := func(t *testing.T, codec string) (master string, stop func()) {
		app.header = plex
		var item struct {
			MediaContainer struct {
				Metadata []struct {
					Media []struct {
						Part []struct {
							Stream []struct {
								ID    json.Number `json:"id"`
								Codec string      `json:"codec"`
							}
						}
					}
				}
			}
		}
		if err := json.Unmarshal(get(t, http.MethodGet, "/library/metadata/"+pair.title.Key.String(), ""), &item); err != nil {
			t.Fatal(err)
		}
		id := ""
		for _, m := range item.MediaContainer.Metadata[0].Media {
			for _, part := range m.Part {
				for _, stream := range part.Stream {
					if stream.Codec == codec {
						id = stream.ID.String()
					}
				}
			}
		}
		if id == "" {
			t.Fatalf("no %s track", codec)
		}
		query := url.Values{
			"path": {"/library/metadata/" + pair.title.Key.String()}, "mediaIndex": {"0"}, "partIndex": {"0"}, "protocol": {"hls"},
			"directPlay": {"0"}, "directStream": {"0"}, "hasMDE": {"1"}, "videoResolution": {"1280x720"}, "maxVideoBitrate": {"4000"},
			"session": {codec}, "subtitles": {"burn"}, "subtitleStreamID": {id},
		}.Encode()
		get(t, http.MethodGet, "/video/:/transcode/universal/decision?"+query, "")
		return "/video/:/transcode/universal/start.m3u8?" + query, func() {
			get(t, http.MethodGet, "/video/:/transcode/universal/stop?session="+codec, "")
		}
	}
	for n, codec := range codecs {
		t.Run(codec, func(t *testing.T) {
			var master string
			var stop func()
			if codec == "ass" {
				master, stop = askPlex(t, codec)
			} else {
				master, stop = askJellyfin(t, n+2)
			}
			defer stop()
			playlist := lines(t, master)[0]
			pieces := lines(t, playlist)
			// The opening pieces are shorter than the rest: take each one's
			// start from the playlist.
			var starts []float64
			at := 0.0
			for line := range strings.SplitSeq(string(get(t, http.MethodGet, playlist, "")), "\n") {
				if rest, ok := strings.CutPrefix(line, "#EXTINF:"); ok {
					d, err := strconv.ParseFloat(strings.TrimRight(rest, ",\r"), 64)
					if err != nil {
						t.Fatal(err)
					}
					starts = append(starts, at)
					at += d
				}
			}
			// Asking for the later place first and then going back starts one
			// conversion near 32 s and another near 12 s, each inside a line.
			for _, seen := range []struct{ from, ends float64 }{{32, 35}, {12, 14}} {
				n := len(starts) - 1
				for n > 0 && starts[n] > seen.from {
					n--
				}
				start := starts[n]
				decode := exec.CommandContext(ctx, ffmpeg, "-v", "error", "-i", "pipe:0", "-an", "-vf", "scale=960:540", "-fps_mode", "passthrough", "-f", "rawvideo", "-pix_fmt", "gray", "pipe:1")
				decode.Stdin = bytes.NewReader(get(t, http.MethodGet, pieces[n], ""))
				picture, err := decode.Output()
				if err != nil {
					t.Fatal(err)
				}
				const size = 960 * 540
				frames := len(picture) / size
				if frames < 24 {
					t.Fatalf("piece at %.0f: %d frames", start, frames)
				}
				for k := range frames {
					white := 0
					for _, level := range picture[k*size : (k+1)*size] {
						if level > 180 {
							white++
						}
					}
					// The film is black, so anything white in it is the subtitle.
					at, shown := start+float64(k)/24, white > size/200
					if at < seen.ends-0.1 && !shown || at > seen.ends+0.1 && shown {
						t.Fatalf("at %.2fs: subtitle shown is %v", at, shown)
					}
				}
			}
		})
	}
}
