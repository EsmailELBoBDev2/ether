package app

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/cluster"
	"github.com/braedonsaunders/ether/internal/clusterconfig"
	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/livetv"
)

func TestLiveCardTakeover(t *testing.T) {
	t.Setenv(config.AcceptRemoteTranscodesEnv, "")
	ctx := t.Context()
	base := setupTestAppConfigured(t, true, Options{}, func(c *config.Config) { c.Server.InternalAddress = "https://127.0.0.1" })
	if _, err := base.db.ExecContext(ctx, "INSERT INTO auth_users(id,plex_id,username,active,stream_limit,created_at,updated_at) VALUES(2,1,'viewer',1,1,0,0),(3,2,'second',1,1,0,0)"); err != nil {
		t.Fatal(err)
	}
	if err := base.users.RefreshViewers(ctx); err != nil {
		t.Fatal(err)
	}
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".ts") {
			io.WriteString(w, "copied")
			return
		}
		w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
		fmt.Fprint(w, "#EXTM3U\n#EXT-X-TARGETDURATION:4\n#EXTINF:4,\n/a.ts\n#EXTINF:4,\n/b.ts\n")
	}))
	defer up.Close()
	ca, key := privateIssuerFiles(t, t.TempDir())
	nodes := []cluster.Node{cardMember(t, "one", false), cardMember(t, "two", true), cardMember(t, "three", false)}
	members := func() []cluster.Node {
		out := append([]cluster.Node(nil), nodes...)
		for i := range out {
			out[i].LastSeen = time.Now()
		}
		return out
	}
	var servers []*App
	for i, n := range nodes {
		a := cardServer(t, base, n.ID, members)
		a.deployment = &deploymentRuntime{settings: clusterconfig.Deployment{CAFile: ca, CAKeyFile: key, RootsFile: ca, InternalAddress: n.InternalAddress}}
		if err := a.buildPrivateCredentials(); err != nil {
			t.Fatal(err)
		}
		a.deployment.autoManaged = true
		a.deployment.protocol.Store(1)
		nodes[i].Incarnation = a.cluster.Self().Incarnation
		servers = append(servers, a)
	}
	worker := servers[1]
	worker.transcoder = newTestTranscodeManagerForNodeControl(t, true)
	for _, encode := range []bool{false, true} {
		name := "copy"
		if encode {
			name = "convert"
		}
		t.Run(name, func(t *testing.T) {
			for _, a := range servers {
				tc := &liveTestTranscoder{probed: &core.MediaInfo{Container: "mpegts", Streams: []core.StreamInfo{
					{Index: 0, Type: "video", Codec: "h264", Width: 1280, Height: 720, FrameRate: 30},
					{Index: 1, Type: "audio", Codec: "aac", Channels: 2, SampleRate: 48000},
				}}, recoveryStarts: make(chan core.Decision, 8)}
				s, err := livetv.New(livetv.Options{DB: base.db, Sealer: base.cfg, Node: a.cluster.Self().ID, Clustered: func() bool { return true }, Transcoder: tc})
				if err != nil {
					t.Fatal(err)
				}
				defer s.Close()
				a.livetv = s
			}
			ch, err := worker.livetv.SaveChannel(ctx, livetv.Channel{ID: name, Name: name, Number: map[bool]string{false: "1", true: "2"}[encode], Kind: "iptv", Enabled: true, StreamURL: up.URL + "/" + name + ".m3u8"})
			if err != nil {
				t.Fatal(err)
			}
			remote := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				r, peer, e := privateRequest(worker.deployment.guard, r)
				if e != nil {
					http.Error(w, e.Error(), 403)
					return
				}
				if r.URL.Path == privatePortCheck {
					w.WriteHeader(204)
					return
				}
				worker.receiveLiveTVWorker(w, r, peer)
			}))
			remote.TLS = worker.deployment.guard.ServerTLS()
			remote.StartTLS()
			defer remote.Close()
			nodes[1].InternalAddress = remote.URL
			for _, a := range servers {
				a.livetv.LineupWritten(ctx)
				a.noteMembers(members(), time.Now(), true)
			}
			a := servers[0]
			a.probeAutoPrivatePeers(ctx, map[string]time.Time{})
			l := sessionLive{app: a, service: a.livetv, cached: a.catalog.CachedGet}
			u := &core.User{ID: 2, Username: "viewer"}
			caps := core.ClientCaps{ClientID: "screen", LiveRecoveryEncode: encode, TranscodeVideoCodecs: []string{"h264"}, TranscodeAudioCodecs: []string{"aac"}}
			id, err := l.Tune(ctx, u, ch.ID, caps, "client")
			if err != nil || !worker.livetv.Running(id) {
				t.Fatalf("tune %q: %v", id, err)
			}
			read := func(tail string) string {
				t.Helper()
				w := httptest.NewRecorder()
				l.Serve(w, httptest.NewRequest("GET", "/player/"+tail, nil), u, id, tail, "./")
				if w.Code != 200 {
					t.Fatalf("%s got %d %s", tail, w.Code, w.Body.String())
				}
				return w.Body.String()
			}
			playlist := func() (int, int, string) {
				t.Helper()
				body := read("index.m3u8")
				_, seq, _ := strings.Cut(body, "#EXT-X-MEDIA-SEQUENCE:")
				first, _, _ := strings.Cut(seq, "\n")
				n, e := strconv.Atoi(first)
				count := strings.Count(body, "#EXTINF:")
				if e != nil || count == 0 {
					t.Fatalf("empty media list %q", body)
				}
				return n, count, body
			}
			n, count, _ := playlist()
			piece := func(n int) {
				t.Helper()
				body := read(fmt.Sprintf("relay/%d.ts", n))
				if encode && !strings.HasPrefix(body, "virtual-ts-segment-") || !encode && body != "copied" {
					t.Errorf("unexpected media %q", body)
				}
			}
			piece(n)
			if got, err := l.LiveVideoEncoded(id); err != nil || got != encode {
				t.Fatalf("before loss encoded %v: %v", got, err)
			}
			remote.Close() // Membership still reports this boot as live.
			if encode {
				if err := l.AllowedSession(ctx, u, ch.ID, id); err != nil {
					t.Errorf("broker access after loss: %v", err)
				}
			}
			next, _, body := playlist()
			if next < n+count || !strings.Contains(body, "#EXT-X-DISCONTINUITY\n") {
				t.Errorf("restarted list after %d + %d: %s", n, count, body)
			}
			piece(next)
			if err := l.TouchLiveSession(ctx, u, id); err != nil {
				t.Errorf("touch: %v", err)
			}
			if info, e := (surfaceLiveTV{app: a}).Session(ctx, id, u); e != nil || info.ID != id {
				t.Errorf("public session after takeover %q: %v", info.ID, e)
			}
			if got, err := l.LiveVideoEncoded(id); err != nil || got != encode {
				t.Errorf("after loss encoded %v: %v", got, err)
			}
			if err := l.Stop(ctx, u, id); err != nil || len(a.livetv.ViewingSessions()) != 0 {
				t.Fatalf("stop after takeover: %v", err)
			}
		})
	}
}
