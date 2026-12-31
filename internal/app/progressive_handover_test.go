package app

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"testing"
)

// Plex for Roku takes a conversion as one continuous stream. The server it
// talks to has no card; another one converts, at the start and after every seek.
func TestRokuStreamIsConvertedByTheOtherServer(t *testing.T) {
	f := newConvertedFilm(t, pairOptions{})
	ctx, db := t.Context(), f.a.db
	query := url.Values{
		"path": {"/library/metadata/" + f.pair.title.Key.String()}, "mediaIndex": {"0"}, "partIndex": {"0"}, "protocol": {"http"},
		"directPlay": {"0"}, "directStream": {"1"}, "hasMDE": {"1"}, "videoQuality": {"100"}, "videoResolution": {"1280x720"}, "maxVideoBitrate": {"4000"}, "session": {"roku"},
	}
	app := &balancedApp{t: t, pair: f.pair, header: http.Header{
		"X-Plex-Token": {"test-owner"}, "X-Plex-Client-Identifier": {"roku"}, "X-Plex-Session-Identifier": {"roku"},
		"X-Plex-Product": {"Plex for Roku"}, "X-Plex-Platform": {"Roku"},
	}}
	ask := func(ctx context.Context, path string, header ...string) *http.Response {
		t.Helper()
		app.next = 0 // everything an app asks reaches the same door
		return app.request(ctx, http.MethodGet, path, "", header...)
	}
	// stream starts the continuous stream at offset seconds and reads its start.
	// The returned end drops the connection, as an app that seeks does. Each
	// stream has to be a new conversion on the server with the card.
	last := map[string]int64{}
	stream := func(offset int) (end func()) {
		t.Helper()
		query.Set("offset", strconv.Itoa(offset))
		resp := ask(ctx, "/video/:/transcode/universal/decision?"+query.Encode())
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("decision at %ds: %d %.200s", offset, resp.StatusCode, body)
		}
		open, cancel := context.WithCancel(ctx)
		resp = ask(open, "/video/:/transcode/universal/start.mkv?"+query.Encode())
		head := make([]byte, 4096)
		if _, err := io.ReadFull(resp.Body, head); err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("stream at %ds: %d %v %.200s", offset, resp.StatusCode, err, head)
		}
		var session, node string
		var generation int64
		rows, err := db.QueryContext(ctx, `SELECT session,node,generation FROM placement_sessions WHERE retired=0`)
		if err != nil {
			t.Fatal(err)
		}
		var all []string
		converted := false
		for rows.Next() {
			if err := rows.Scan(&session, &node, &generation); err != nil {
				t.Fatal(err)
			}
			all = append(all, session+" on "+node)
			if session != f.session && node == f.converter && generation > last[session] {
				converted, last[session] = true, generation
			}
		}
		rows.Close()
		if !converted {
			t.Fatalf("at %ds the stream is not converted by %s: %v", offset, f.converter, all)
		}
		return func() { cancel(); resp.Body.Close() }
	}
	end := stream(0)
	for _, offset := range []int{30, 10, 45} {
		end()
		end = stream(offset)
	}
	// The owner's Roku also asks for a byte range of the running stream and then
	// starts it again, as ether-2 logged it: the same answer as from one server.
	ranged := ask(ctx, "/video/:/transcode/universal/start.mkv?"+query.Encode(), "Range", "bytes=606-")
	ranged.Body.Close()
	if ranged.StatusCode != http.StatusRequestedRangeNotSatisfiable && ranged.StatusCode != http.StatusPartialContent {
		t.Fatalf("byte range of the running stream: %d", ranged.StatusCode)
	}
	again := ask(ctx, "/video/:/transcode/universal/start.mkv?"+query.Encode())
	if _, err := io.ReadFull(again.Body, make([]byte, 4096)); err != nil || again.StatusCode != http.StatusOK {
		t.Fatalf("start again: %d %v", again.StatusCode, err)
	}
	again.Body.Close()
	// A Roku also stops the transcode and starts again in the same moment.
	end()
	if resp := ask(ctx, "/video/:/transcode/universal/stop?session=roku"); resp.StatusCode != http.StatusOK {
		t.Fatalf("stop: %d", resp.StatusCode)
	} else {
		resp.Body.Close()
	}
	end = stream(20)
	end()
}
