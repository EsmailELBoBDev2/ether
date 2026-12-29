package livetv

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/transcode"
)

func TestLivePlaylistResumesAfterSilentPause(t *testing.T) {
	for _, action := range []string{"playlist", "piece", "other device"} {
		t.Run(action, func(t *testing.T) { testSilentLivePause(t, action) })
	}
}

func testSilentLivePause(t *testing.T, action string) {
	var elapsed atomic.Int64
	var opened atomic.Int32
	start := time.Now()
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/live.m3u8" {
			opened.Add(1)
			fmt.Fprint(w, "#EXTM3U\n#EXT-X-TARGETDURATION:4\n#EXTINF:4,\npart.ts\n")
			return
		}
		w.Header().Set("Content-Type", "video/mp2t")
		fmt.Fprint(w, "live piece")
	}))
	defer up.Close()
	s := testService(t, Options{
		HTTPClient: up.Client(),
		Now:        func() time.Time { return start.Add(time.Duration(elapsed.Load())) },
	})
	c, err := s.SaveChannel(t.Context(), Channel{
		ID: "pause", Number: "1", Name: "Pause", Kind: "iptv", Enabled: true,
		StreamURL: up.URL + "/live.m3u8",
	})
	if err != nil {
		t.Fatal(err)
	}
	u := &core.User{ID: 1, IsOwner: true, StreamLimit: 1}
	info, err := s.Tune(t.Context(), u, c.ID, core.ClientCaps{ClientID: "tv", Protocol: "plex"})
	if err != nil {
		t.Fatal(err)
	}
	list := func(id string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		s.ServePlaylist(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/index.m3u8", nil), id, u)
		return w
	}
	part := func(id string, n int) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		s.ServeRelaySegment(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, fmt.Sprintf("/relay/%d.ts", n), nil), id, n, u)
		return w
	}
	if w := list(info.ID); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "#EXTINF:") {
		t.Fatalf("initial manifest = %d %q", w.Code, w.Body.String())
	}
	piece := part(info.ID, 0)
	if piece.Code != http.StatusOK || piece.Body.String() != "live piece" {
		t.Fatalf("initial media = %d %q", piece.Code, piece.Body.String())
	}

	// This player makes no playlist or piece requests while paused.
	elapsed.Store(int64(31 * time.Second))
	s.expireSessions()
	if views := s.ViewingSessions(); len(views) != 0 {
		t.Fatalf("silent app still counts as a viewer: %+v", views)
	}
	s.mu.Lock()
	ss := s.sessions[info.ID]
	s.mu.Unlock()
	if ss == nil {
		t.Fatal("idle sweep removed the live address")
	}
	ss.mu.Lock()
	output, reserved := ss.owned, ss.reserved
	ss.mu.Unlock()
	if output != nil || reserved || s.sessionGrant(ss) != nil {
		t.Fatal("idle sweep kept the output, provider grant, or viewer slot")
	}
	elapsed.Store(int64(5 * time.Minute))
	s.expireSessions()
	if action == "other device" {
		second, err := s.Tune(t.Context(), u, c.ID, core.ClientCaps{ClientID: "second", Protocol: "plex"})
		if err != nil {
			t.Fatal(err)
		}
		if w := part(second.ID, 0); w.Code != http.StatusOK {
			t.Fatalf("second device failed to get media: %d", w.Code)
		}
		if w := part(info.ID, 0); w.Code != http.StatusTooManyRequests {
			t.Fatalf("resume with the only place already occupied: %d", w.Code)
		}
		if w := part(second.ID, 0); w.Code != http.StatusOK {
			t.Fatalf("resuming took the second device's place: %d", w.Code)
		}
		if err := s.Stop(t.Context(), second.ID, u); err != nil {
			t.Fatal(err)
		}
	}
	before := opened.Load()
	if action == "piece" {
		if w := part(info.ID, 0); w.Code != http.StatusTemporaryRedirect {
			t.Fatalf("old media address after pause = %d %q", w.Code, w.Body.String())
		}
	}
	playlist := list(info.ID)
	if playlist.Code != http.StatusOK || !strings.Contains(playlist.Body.String(), "#EXTINF:") {
		t.Fatalf("original play's playlist after pause = %d %q", playlist.Code, playlist.Body.String())
	}
	m := regexp.MustCompile("/relay/([0-9]+)[.]ts").FindStringSubmatch(playlist.Body.String())
	if len(m) != 2 {
		t.Fatalf("no numbered piece: %s", playlist.Body.String())
	}
	n, err := strconv.Atoi(m[1])
	if err != nil || n <= 0 {
		t.Fatalf("new output reused the original piece number: %q", m[1])
	}
	piece = part(info.ID, n)
	if piece.Code != http.StatusOK || piece.Body.String() != "live piece" {
		t.Fatalf("resumed media = %d %q", piece.Code, piece.Body.String())
	}
	if action != "other device" && opened.Load() <= before {
		t.Fatal("resume did not reopen the provider")
	}
}

func TestPausedConvertedChannelReleasesItsOutput(t *testing.T) {
	for _, mode := range []string{"killed app", "polling", "another viewer", "no unread pieces"} {
		t.Run(mode, func(t *testing.T) {
			var elapsed atomic.Int64
			start := time.Unix(50_000, 0).UTC()
			s := testService(t, Options{Now: func() time.Time { return start.Add(time.Duration(elapsed.Load())) }, Transcoder: &pauseBroadcastTranscoder{}})
			c, err := s.SaveChannel(t.Context(), testChannel())
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			b := &broadcast{ctx: ctx, cancel: cancel, segment: 2 * time.Second, providerBacked: true, renditions: map[string]*broadcastRendition{}}
			h := &stagedChannel{s: s, c: c, now: start, b: b, tag: s.programmePolicy(t.Context(), Programme{Item: c.Items[0]})}
			index := &stagedIndex{name: "converted"}
			index.run(h.tag, 0, h.now, 3, 720)
			r := h.rendition("converted", 720, index)
			key := broadcastKey{channelID: h.c.ID}
			s.broadcasts.mu.Lock()
			s.broadcasts.outputs = map[broadcastKey]*broadcast{key: h.b}
			s.broadcasts.mu.Unlock()
			attach := func(id string) *session {
				ss := h.viewer(id, r, core.ClientCaps{})
				ss.ctx, ss.cancel = context.WithCancel(t.Context())
				ss.info.StartedAt = h.now
				ss.broadcast.registry = &s.broadcasts
				h.s.mu.Lock()
				h.s.sessions[id] = ss
				h.s.mu.Unlock()
				return ss
			}
			paused := attach("paused")
			var watching *session
			if mode == "another viewer" {
				watching = attach("watching")
			}
			piece := func(ss *session, n int, want string) {
				t.Helper()
				w := httptest.NewRecorder()
				h.s.ServeRelaySegment(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/relay/0.ts", nil), ss.info.ID, n, &ss.user)
				if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), want) {
					t.Fatalf("%s media = %d %q", ss.info.ID, w.Code, w.Body.String())
				}
			}
			list := func() string {
				t.Helper()
				w := httptest.NewRecorder()
				h.s.ServePlaylist(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/index.m3u8", nil), paused.info.ID, &paused.user)
				if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "#EXTINF:") {
					t.Fatalf("paused media playlist = %d %q", w.Code, w.Body.String())
				}
				return w.Body.String()
			}
			frozen := list()
			piece(paused, 0, "converted ts")
			if mode == "no unread pieces" {
				piece(paused, 2, "converted ts")
			}
			for second := 10; second <= 300; second += 10 {
				elapsed.Store(int64(time.Duration(second) * time.Second))
				if watching != nil {
					piece(watching, 0, "converted ts")
				}
				// A paused client can keep asking for the playlist without
				// taking any media. The last 2 minutes decide the release.
				if mode != "killed app" && list() != frozen {
					t.Fatal("paused playlist changed before a media request")
				}
				h.s.expireSessions()
				if second == 40 && mode == "killed app" {
					break
				}
				if second >= 120 && mode == "polling" && s.broadcasts.running(key) != nil {
					t.Fatal("polling viewer kept or restarted the output")
				}
			}
			h.b.mu.Lock()
			closed, viewers := h.b.closed, h.b.viewers
			h.b.mu.Unlock()
			wantViewers := 0
			if watching != nil || mode == "no unread pieces" {
				wantViewers = 1
			}
			if closed != (wantViewers == 0) || viewers != wantViewers {
				t.Fatalf("old converted output: closed=%t, viewers=%d", closed, viewers)
			}
			if watching != nil {
				piece(watching, 0, "converted ts")
			}
			if mode != "polling" {
				return
			}
			// A different TV opened this channel meanwhile. The resumed
			// viewer joins it without losing the pending piece it was given.
			resumedCtx, stopResumed := context.WithCancel(t.Context())
			defer stopResumed()
			picture, format := s.libraryPictureFor(key, false)
			picture.grant.Release()
			step := picture.ladder().step(paused.caps)
			id := fmt.Sprintf("channel-%s-%d-%d", h.c.ID, step.height, step.kbps)
			fresh := &broadcast{ctx: resumedCtx, cancel: stopResumed, logger: s.logger(), picture: picture, format: format,
				segment: 2 * time.Second, providerBacked: true, renditions: map[string]*broadcastRendition{}}
			next := &stagedIndex{name: "live edge"}
			next.run(h.tag, 0, start.Add(5*time.Minute), 3, 720)
			h.b = fresh
			h.rendition(id, step.height, next)
			s.broadcasts.mu.Lock()
			s.broadcasts.outputs[key] = fresh
			s.broadcasts.mu.Unlock()
			piece(paused, 1, "converted ts")
			if resumed := list(); resumed == frozen || !strings.Contains(resumed, "relay/3.ts") {
				t.Fatalf("playlist did not advance beyond the retained pieces: %s", resumed)
			}
		})
	}
}

type pauseBroadcastTranscoder struct {
	fakeTranscoder
	broadcastFakeRunner
}

var _ transcode.ContinuousRunner = (*pauseBroadcastTranscoder)(nil)

// oneStream is a limit of one stream in all, for channels and films alike.
type oneStream struct {
	*fakePlayback
	mu       sync.Mutex
	taken    string
	draining atomic.Bool
}

func (o *oneStream) Draining() bool { return o.draining.Load() }

func (o *oneStream) BeginChannel(_ *core.User, _ core.ClientCaps, id string) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.draining.Load() || o.taken != "" && o.taken != id {
		return core.ErrStreamLimit
	}
	o.taken = id
	return nil
}

func (o *oneStream) EndChannel(id string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.taken == id {
		o.taken = ""
	}
}

// A paused player asks for its playlist and for nothing else. It keeps its channel
// for as long as nobody else needs the place, and is the first to give way then.
func TestAPausedChannelGivesWay(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "#EXTM3U\n#EXTINF:4,\npart.ts\n") }))
	defer up.Close()
	for _, limit := range []string{"Silo before first piece", "one connection at the provider", "one connection, Silo reports", "one connection, the app reports", "one stream on the server", "one stream for the viewer"} {
		t.Run(limit, func(t *testing.T) {
			report := func(string, string) {} // Vela says what it does all the time
			var passed atomic.Int64
			start := time.Now()
			o := Options{HTTPClient: up.Client(), Now: func() time.Time { return start.Add(time.Duration(passed.Load())) }}
			connections, viewer := 0, &core.User{ID: 1}
			restarting := func(bool) {}         // Ether waits for its restart
			film := func() error { return nil } // somebody starts a film
			switch limit {
			case "Silo before first piece", "one connection at the provider", "one connection, Silo reports", "one connection, the app reports":
				connections = 1
			case "one stream for the viewer":
				viewer.StreamLimit = 1
				fallthrough // playback counts the viewer's streams as well as the server's
			case "one stream on the server":
				server := &oneStream{fakePlayback: &fakePlayback{}}
				o.Playback = server
				restarting = server.draining.Store
				film = func() error { return server.BeginChannel(nil, core.ClientCaps{}, "film") }
			}
			s := testService(t, o)
			if _, err := s.ImportSource(t.Context(), Source{ID: "provider", Name: "Provider", MaxConnections: connections,
				Playlist: "#EXTM3U\n#EXTINF:-1,One\n" + up.URL + "/one.m3u8\n#EXTINF:-1,Two\n" + up.URL + "/two.m3u8\n"}); err != nil {
				t.Fatal(err)
			}
			channels, err := s.Channels(t.Context())
			if err != nil || len(channels) != 2 {
				t.Fatalf("%d channels, %v", len(channels), err)
			}
			tune := func(device string, channel int) (string, error) {
				caps := core.ClientCaps{ClientID: device}
				if limit == "one connection, Silo reports" || limit == "Silo before first piece" {
					caps.Protocol = "silo"
				}
				info, err := s.Tune(t.Context(), viewer, channels[channel].ID, caps)
				return info.ID, err
			}
			piece := func(id string) error {
				ss, err := s.getSession(t.Context(), id, viewer)
				if err != nil {
					return err
				}
				s.touchMedia(ss)
				_, err = s.getSession(t.Context(), id, viewer)
				return err
			}
			pause := func(id string, d time.Duration) {
				for at := time.Duration(0); at < d; at += 4 * time.Second {
					passed.Add(int64(4 * time.Second))
					if limit != "one connection, Silo reports" {
						s.ServePlaylist(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/index.m3u8", nil), id, viewer)
					}
					report(id, "paused")
					s.expireSessions()
				}
			}
			if limit == "one connection, the app reports" || limit == "one connection, Silo reports" {
				report = func(id, state string) {
					_ = s.TouchLiveSession(core.WithVelaLivePlayback(t.Context(), core.VelaLivePlayback{State: state}), viewer, id)
				}
			}
			watch := func(device string, channel int) string {
				t.Helper()
				id, err := tune(device, channel)
				if err != nil {
					t.Fatalf("%s: %v", device, err)
				}
				if err := piece(id); err != nil {
					t.Fatal(err)
				}
				return id
			}

			if limit == "Silo before first piece" {
				id, err := tune("first", 0)
				if err != nil {
					t.Fatal(err)
				}
				for seq := uint64(1); seq <= 12; seq++ {
					passed.Add(int64(10 * time.Second))
					s.ServePlaylist(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/index.m3u8", nil), id, viewer)
					ctx := core.WithLiveApp(t.Context(), "silo")
					err = s.TouchLiveSession(core.WithVelaLivePlayback(ctx, core.VelaLivePlayback{State: "paused", Sequence: seq}), viewer, id)
					if seq <= 3 && err != nil {
						t.Fatal(err)
					}
					s.expireSessions()
				}
				if _, err = s.getSession(t.Context(), id, viewer); err == nil {
					t.Fatal("pause without a piece held the only line")
				}
				watch("second", 1)
				return
			}
			first := watch("first", 0)
			pause(first, 20*time.Second)
			if _, err := tune("second", 1); !errors.Is(err, core.ErrStreamLimit) {
				t.Fatalf("somebody took the place of a viewer who got a picture 20 seconds ago: %v", err)
			}
			pause(first, 5*time.Minute)
			if err := piece(first); err != nil {
				t.Fatalf("a pause of five minutes ended the channel: %v", err)
			}
			if _, err := tune("second", 1); !errors.Is(err, core.ErrStreamLimit) {
				t.Fatalf("somebody took the place of a viewer who plays on: %v", err)
			}

			if limit == "one connection, the app reports" || limit == "one connection, Silo reports" {
				// It plays, and its next piece is slow to come.
				for range 15 {
					passed.Add(int64(4 * time.Second))
					report(first, "playing")
					s.expireSessions()
				}
				if _, err := tune("second", 1); !errors.Is(err, core.ErrStreamLimit) {
					t.Fatalf("somebody took the place of an app that says it plays: %v", err)
				}
			}

			pause(first, time.Minute)
			restarting(true)
			if err := piece(first); err != nil {
				t.Fatalf("playing on just before a restart ended the channel: %v", err)
			}
			restarting(false)
			pause(first, time.Minute)
			second := watch("second", 1)
			if err := piece(first); err == nil {
				t.Error("the paused channel took its place back from somebody who watches")
			}
			if err := piece(second); err != nil {
				t.Errorf("the second viewer lost the channel: %v", err)
			}

			if connections == 1 {
				// Two on one channel share its connection. While one watches, the
				// other one's end would free nothing.
				third := watch("third", 1)
				for range 15 {
					pause(second, 4*time.Second)
					if err := piece(third); err != nil {
						t.Fatal(err)
					}
				}
				if _, err := tune("fourth", 0); !errors.Is(err, core.ErrStreamLimit) {
					t.Errorf("somebody took the connection of a viewer who watches: %v", err)
				}
				if err := piece(second); err != nil {
					t.Errorf("a pause ended for a connection that did not get free: %v", err)
				}
				for range 15 {
					pause(second, 4*time.Second)
					pause(third, 4*time.Second)
				}
				fourth := watch("fourth", 0)

				// Its provider falls silent. The reconnect screen keeps the
				// channel, but not from somebody who needs the connection.
				ss, err := s.getSession(t.Context(), fourth, viewer)
				if err != nil {
					t.Fatal(err)
				}
				tl := newOwnedTimeline("silent", s.o.Logger, o.Now, 0, nil)
				tl.recoverySince = o.Now()
				ss.mu.Lock()
				ss.owned = &ownedLease{tl: tl, release: ss.owned.close}
				ss.mu.Unlock()
				passed.Add(int64(8 * time.Second))
				if _, err := tune("fifth", 1); !errors.Is(err, core.ErrStreamLimit) {
					t.Errorf("somebody took the connection after 8 seconds of silence: %v", err)
				}
				if s.makeRoom(t.Context(), need{account: "provider"}) {
					t.Error("another channel's recovery took the connection")
				}
				passed.Add(int64(4 * time.Second))
				if err := piece(fourth); err != nil {
					t.Errorf("a silent channel ended although nobody needs its place: %v", err)
				}
				watch("fifth", 1)
				return
			}

			pause(second, time.Minute)
			if err := film(); err != nil {
				t.Errorf("a paused channel kept a film from starting: %v", err)
			}
		})
	}
}
