package app

import (
	"encoding/json"
	"html"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

func plexDoorPlay(app *balancedApp, hls bool) (id, file, playlist string, stop func()) {
	t := app.t
	t.Helper()
	id = "plex-door"
	key := app.pair.title.Key.String()
	app.header = http.Header{"X-Plex-Token": {"test-owner"}, "X-Plex-Client-Identifier": {"tv"}, "X-Plex-Session-Identifier": {"player"}, "X-Plex-Product": {"Plex for Apple TV"}, "Accept": {"application/json"}}
	query := "?path=/library/metadata/" + key + "&session=" + id + "&mediaIndex=0&partIndex=0&hasMDE=1"
	dash := os.Getenv("ETHER_TEST_PLEX_MODE") == "dash"
	if dash {
		app.header.Set("X-Plex-Product", "Plex Web")
		query += "&directPlay=0&directStream=0&protocol=dash&maxVideoBitrate=350"
	} else if hls {
		query += "&directPlay=0&directStream=0&protocol=hls&maxVideoBitrate=350"
	} else {
		query += "&directPlay=1&directStream=1&protocol=http"
	}
	raw := app.call("GET", "/video/:/transcode/universal/decision"+query, "")
	if dash {
		playlist = "/video/:/transcode/universal/start.mpd" + query
	} else if hls {
		playlist = "/video/:/transcode/universal/start.m3u8" + query
	} else {
		var page struct {
			MediaContainer struct {
				Metadata []struct {
					Media []struct{ Part []struct{ Key string } }
				}
			}
		}
		if json.Unmarshal(raw, &page) != nil || len(page.MediaContainer.Metadata) == 0 || len(page.MediaContainer.Metadata[0].Media) == 0 || len(page.MediaContainer.Metadata[0].Media[0].Part) == 0 {
			t.Fatalf("no part in decision %.300s", raw)
		}
		file = page.MediaContainer.Metadata[0].Media[0].Part[0].Key
	}
	stop = func() {
		timeline := "/:/timeline?ratingKey=" + key + "&key=/library/metadata/" + key + "&time=15000&duration=65000&session=" + id + "&state="
		app.call("GET", timeline+"playing", "")
		if hls {
			app.call("GET", "/video/:/transcode/universal/stop?session="+id, "")
		}
		app.call("GET", timeline+"stopped", "")
	}
	return
}

func TestPlexDoorLoss(t *testing.T) {
	t.Setenv("ETHER_TEST_DOOR_APP", "plex")
	for _, mode := range []string{"drain", "part", "hls", "read", "dash", "stop"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("ETHER_TEST_PLEX_MODE", mode)
			if mode == "drain" {
				t.Setenv("ETHER_TEST_DOOR_DRAIN", "1")
			}
			if mode == "part" {
				t.Setenv("ETHER_TEST_DOOR_FILE", "1")
			}
			TestJellyfinDoorLoss(t)
		})
	}
}

func plexDASH(app *balancedApp, playlist string) ([]byte, []string) {
	t := app.t
	raw := app.call("GET", playlist, "")
	base, _ := url.Parse(playlist)
	piece := func(attr string, n int) string {
		m := regexp.MustCompile(attr + `="([^"]+)"`).FindSubmatch(raw)
		if m == nil {
			t.Fatalf("missing DASH %s", attr)
		}
		u, err := base.Parse(strings.NewReplacer("$RepresentationID$", "0", "$Number$", strconv.Itoa(n)).Replace(html.UnescapeString(string(m[1]))))
		if err != nil {
			t.Fatal(err)
		}
		return u.RequestURI()
	}
	var segments []string
	for i := 0; i < 6; i++ {
		segments = append(segments, piece("media", i))
	}
	return app.call("GET", piece("initialization", 0), ""), segments
}
