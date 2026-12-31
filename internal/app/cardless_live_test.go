package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/livetv"
	"github.com/braedonsaunders/ether/internal/livetv/dvr"
)

// homedOn is a channel ID that two servers without a card read on the first one.
func homedOn(name string, on, other *App) string {
	for n := 0; ; n++ {
		id := fmt.Sprintf("%s-%d", name, n)
		if livetv.ViewerRoute(id, on.cluster.Self().ID) < livetv.ViewerRoute(id, other.cluster.Self().ID) {
			return id
		}
	}
}

// oneLinePair is two servers without a video card that share an account with
// one provider line.
type oneLinePair struct {
	t       *testing.T
	pair    *serverPair
	channel string
	viewer  *core.User
	leave   [2]func() // ends a server's Live TV placement
}

func newOneLinePair(t *testing.T, o ...pairOptions) *oneLinePair {
	t.Helper()
	t.Setenv(cardlessEnv, "1")
	var options pairOptions
	if len(o) > 0 {
		options = o[0]
	}
	p := newServerPairWith(t, options)
	ctx := t.Context()
	a, b := p.apps[0], p.apps[1]
	media, err := exec.CommandContext(ctx, p.ffmpeg, "-v", "error", "-f", "lavfi", "-i", "testsrc2=size=320x240:rate=24", "-f", "lavfi", "-i", "sine=frequency=440", "-t", "4", "-c:v", "libx264", "-preset", "ultrafast", "-g", "24", "-c:a", "aac", "-f", "mpegts", "pipe:1").Output()
	if err != nil {
		t.Fatal(err)
	}
	opening := time.Now()
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/player_api.php" && r.URL.Query().Get("action") == "get_live_streams":
			fmt.Fprint(w, `[{"stream_id":1,"name":"News","stream_type":"live"}]`)
		case r.URL.Path == "/player_api.php" && r.URL.Query().Get("action") != "":
			fmt.Fprint(w, `[]`)
		case r.URL.Path == "/player_api.php":
			fmt.Fprint(w, `{"user_info":{"auth":1,"status":"Active","max_connections":"1","allowed_output_formats":["m3u8"]},"server_info":{}}`)
		case r.URL.Path == "/xmltv.php":
			fmt.Fprint(w, `<?xml version="1.0"?><tv></tv>`)
		case strings.HasSuffix(r.URL.Path, ".ts"):
			w.Header().Set("Content-Type", "video/mp2t")
			w.Write(media)
		default:
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			n := int(time.Since(opening) / (4 * time.Second))
			fmt.Fprintf(w, "#EXTM3U\n#EXT-X-TARGETDURATION:4\n#EXT-X-MEDIA-SEQUENCE:%d\n#EXTINF:4,\n/s%d.ts\n#EXTINF:4,\n/s%d.ts\n#EXTINF:4,\n/s%d.ts\n", n, n, n+1, n+2)
		}
	}))
	t.Cleanup(up.Close)
	var leave [2]func()
	for n, s := range p.apps {
		if err := s.cfg.Update(func(c *config.Config) error {
			c.LiveTV.DVR.MinFreeGB = -1 // the test's disk is small
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		leave[n] = s.startLiveTVPlacement(context.WithoutCancel(ctx))
		t.Cleanup(leave[n])
	}
	until(t, "live placement", func() bool {
		return a.liveTVWorkAllowed() && b.liveTVWorkAllowed() && a.playStore().Enabled() && b.playStore().Enabled()
	})
	if _, err := a.livetv.ImportSource(ctx, livetv.Source{ID: "limited", Name: "Limited", Auth: &livetv.SourceAuth{Type: "xtream", Server: up.URL, Username: "u", Password: "p"}, LoginPool: true, TuneGapSeconds: -1}); err != nil {
		t.Fatal(err)
	}
	b.livetv.LineupWritten(ctx)
	list, err := a.livetv.Channels(ctx)
	if err != nil || len(list) != 1 {
		t.Fatal("expected one channel", len(list), err)
	}
	viewer, err := a.users.Owner(ctx)
	if err != nil {
		t.Fatal(err)
	}
	until(t, "each server can call the other", func() bool {
		for n, s := range p.apps {
			nodes, err := s.cluster.Nodes(ctx)
			if err != nil || len(nodes) != 2 {
				return false
			}
			for _, node := range nodes {
				if node.ID == p.apps[1-n].cluster.Self().ID && (!liveRelayMember(node) || !s.livePortReady(node) || node.Caps.LiveTVRecorder == "") {
					return false
				}
			}
		}
		return true
	})
	return &oneLinePair{t: t, pair: p, channel: list[0].ID, viewer: viewer, leave: leave}
}

// watch tunes the channel on one server for a device of its own, reads its
// list and returns how to stop it.
func (o *oneLinePair) watch(server int, device string) (stop func()) {
	t := o.t
	t.Helper()
	ctx := t.Context()
	s := surfaceLiveTV{app: o.pair.apps[server], surface: "plex"}
	info, err := s.TuneWithSession(ctx, o.viewer, o.channel, core.ClientCaps{ClientID: device}, device)
	if err != nil {
		t.Fatalf("%s on server %d: %v", device, server, err)
	}
	w := httptest.NewRecorder()
	s.ServePlaylist(w, httptest.NewRequestWithContext(ctx, "GET", "/live/index.m3u8", nil), info.ID, o.viewer)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "#EXTINF:") {
		t.Fatalf("%s on server %d: playlist %d %.180s", device, server, w.Code, w.Body.String())
	}
	return func() {
		if err := s.Stop(context.WithoutCancel(ctx), info.ID, o.viewer); err != nil {
			t.Error(err)
		}
	}
}

func (o *oneLinePair) oneLine() {
	o.t.Helper()
	var lines int
	if err := o.pair.apps[0].db.QueryRowContext(o.t.Context(), "SELECT count(*) FROM livetv_login_slots").Scan(&lines); err != nil || lines != 1 {
		o.t.Fatalf("%d provider lines in use: %v", lines, err)
	}
}

// record asks for the channel to be recorded and wakes the given server first.
func (o *oneLinePair) record(first int) {
	t := o.t
	t.Helper()
	ctx := t.Context()
	job := dvr.Job{ID: "show", UserID: o.viewer.ID, Programme: dvr.Programme{ID: "show", ChannelID: o.channel, Title: "Evening News", Start: time.Now(), End: time.Now().Add(10 * time.Minute)}}
	if err := o.pair.apps[0].liveDVRLibrary.store.InsertJob(ctx, &job); err != nil {
		t.Fatal(err)
	}
	o.pair.apps[first].livetv.WakeRecorder()
}

func (o *oneLinePair) recorded() {
	t := o.t
	t.Helper()
	var last dvr.Job
	defer func() {
		if t.Failed() {
			t.Logf("recording: %s %q", last.Status, last.Reason)
		}
	}()
	until(t, "the recording has media", func() bool {
		j, err := o.pair.apps[0].liveDVRLibrary.store.Job(t.Context(), "show")
		last = j
		return err == nil && j.Status == dvr.JobRecording && j.RecordingID != ""
	})
}

// A viewer at the other door joins the channel that is already read, at once.
func TestCardlessChannelIsReadOnce(t *testing.T) {
	for first := range 2 {
		t.Run(fmt.Sprintf("first_on_%d", first), func(t *testing.T) {
			o := newOneLinePair(t)
			defer o.watch(first, "one")()
			defer o.watch(1-first, "two")()
			o.oneLine()
		})
	}
}

// Someone watches a channel and it is due to be recorded: the server that
// reads it records it, whichever server looks first.
func TestCardlessRecordingJoinsViewer(t *testing.T) {
	for server := range 2 {
		t.Run(fmt.Sprintf("viewer_on_%d", server), func(t *testing.T) {
			o := newOneLinePair(t)
			defer o.watch(server, "one")()
			reading := 0
			if len(o.pair.apps[1].livetv.ViewingSessions()) > 0 {
				reading = 1
			}
			o.record(1 - reading)
			o.recorded()
			o.oneLine()
		})
	}
}

// A recording runs; viewers at either door join it.
func TestCardlessViewerJoinsRecording(t *testing.T) {
	o := newOneLinePair(t)
	o.record(0)
	o.recorded()
	defer o.watch(0, "one")()
	defer o.watch(1, "two")()
	o.oneLine()
}

// A server that gives Live TV up has ended what it read, and says so: the
// server a viewer is on takes the channel on at once, while the other is still
// there. A plain 503 would be a fault, and faults are waited out.
func TestReleasedServerHandsItsChannelOn(t *testing.T) {
	o := newOneLinePair(t)
	ctx := t.Context()
	home := 0
	if livetv.ViewerRoute(o.channel, o.pair.apps[1].cluster.Self().ID) < livetv.ViewerRoute(o.channel, o.pair.apps[0].cluster.Self().ID) {
		home = 1
	}
	gone, stays := o.pair.apps[home], o.pair.apps[1-home]
	s := surfaceLiveTV{app: stays, surface: "plex"}
	info, err := s.TuneWithSession(ctx, o.viewer, o.channel, core.ClientCaps{ClientID: "tv"}, "tv")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Stop(context.WithoutCancel(ctx), info.ID, o.viewer)
	read := func() {
		t.Helper()
		w := httptest.NewRecorder()
		s.ServePlaylist(w, httptest.NewRequestWithContext(ctx, "GET", "/live/index.m3u8", nil), info.ID, o.viewer)
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "#EXTINF:") {
			t.Fatalf("playlist %d %.180s", w.Code, w.Body.String())
		}
	}
	read()
	if len(gone.livetv.ViewingSessions()) != 1 || len(stays.livetv.ViewingSessions()) != 0 {
		t.Fatal("the channel is not read by the server it is at home on")
	}

	o.leave[home]()

	p, current := stays.routedPlay(info.ID)
	if p == nil {
		t.Fatal("no play to hand on")
	}
	if _, err := sendLiveTVWorker[bool](ctx, stays, "running", liveTVWorkRequest{ID: current}); !errors.Is(err, errLiveReleased) {
		t.Fatalf("the server that gave Live TV up answered: %v", err)
	}
	until(t, "the server that stays reads the channel", func() bool {
		read()
		return len(stays.livetv.ViewingSessions()) == 1
	})
	o.oneLine()
}

// A door goes on with its play of a channel only so long without the database,
// unless no server reaches it. A request that asked just before it knew that
// goes on when it does, not when its app gives up.
func TestDoorStopsAskingWhenNoServerHasTheDatabase(t *testing.T) {
	var freeze func(bool)
	o := newOneLinePair(t, pairOptions{through: func(database string) string {
		u, err := url.Parse(database)
		if err != nil {
			t.Fatal(err)
		}
		u.Host, freeze = freezableProxy(t, u.Host)
		return u.String()
	}})
	ctx := t.Context()
	home := 0
	if livetv.ViewerRoute(o.channel, o.pair.apps[1].cluster.Self().ID) < livetv.ViewerRoute(o.channel, o.pair.apps[0].cluster.Self().ID) {
		home = 1
	}
	door := o.pair.apps[1-home]
	s := surfaceLiveTV{app: door, surface: "plex"}
	info, err := s.TuneWithSession(ctx, o.viewer, o.channel, core.ClientCaps{ClientID: "tv"}, "tv")
	if err != nil {
		t.Fatal(err)
	}
	p, _ := door.routedPlay(info.ID)
	if p == nil {
		t.Fatal("the door has no play")
	}
	record := p.snapshotRecord()

	freeze(true)
	defer freeze(false)
	until(t, "the door needs the database for its play", func() bool {
		return door.dbAvail.Down() && !door.playStore().Readable(ctx, record)
	})
	found := make(chan error, 1)
	go func() {
		kept, _, err := door.findLive(ctx, info.ID)
		if err == nil && kept != p {
			err = errors.New("another play")
		}
		found <- err
	}()
	until(t, "the request waits for the record", func() bool {
		stacks := make([]byte, 4<<20)
		for _, g := range strings.Split(string(stacks[:runtime.Stack(stacks, true)]), "\n\n") {
			if strings.Contains(g, "(*App).findLive") && strings.Contains(g, "(*PlayStore).Lookup") {
				return true
			}
		}
		return false
	})
	door.noteRound(&placeRound{asked: time.Now(), since: door.dbAvail.State().DownSince})
	until(t, "the door goes on with its play", func() bool {
		select {
		case err = <-found:
			return true
		default:
			return false
		}
	})
	if err != nil {
		t.Fatal(err)
	}
}
