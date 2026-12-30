package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/clusterconfig"
	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend/kit/ids"
	"github.com/braedonsaunders/ether/internal/identity"
)

type doorReady struct{ URL, Join, Token string }

// The fixture starts one full server in a child process so losing it runs
// neither broker cleanup nor graceful drain. The other lives in the test.
func TestJellyfinDoorLoss(t *testing.T) {
	t.Setenv(config.DatabaseURLEnv, "")
	t.Setenv(config.NodeRolesEnv, "")
	t.Setenv("ETHER_DEPLOYMENT_FILE", "")
	dir := os.Getenv("ETHER_TEST_DOOR_DIR")
	child := dir != ""
	if !child {
		dir = t.TempDir()
	}
	movie := filepath.Join(dir, "movie.mp4")
	ready := filepath.Join(dir, "ready")
	p := &serverPair{title: core.Title{Key: core.MovieKey(999), Type: core.TypeMovie, IDs: core.IDs{TMDB: 999}, Title: "Pair Fixture", Year: 2000, Released: time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)}}
	p.ffmpeg, _ = exec.LookPath("ffmpeg")
	p.ffprobe, _ = exec.LookPath("ffprobe")
	ctx := t.Context()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	if !child {
		p.database = clusterSchemaURL(t)
		out, err := exec.CommandContext(ctx, p.ffmpeg, "-v", "error", "-f", "lavfi", "-i", "testsrc2=size=640x360:rate=24", "-f", "lavfi", "-i", "sine=frequency=440", "-t", "65", "-c:v", "libx264", "-preset", "ultrafast", "-c:a", "aac", "-movflags", "+faststart", movie).CombinedOutput()
		if err != nil {
			t.Fatalf("fixture: %v %s", err, out)
		}
	} else {
		p.database = os.Getenv("ETHER_TEST_DOOR_SCHEMA")
	}
	var err error
	p.media, err = os.ReadFile(movie)
	check(err)
	if child {
		p.startMember(t, filepath.Join(dir, "a"), 0, true)
		a := p.apps[0]
		tok, _, err := clusterconfig.NewToken(ctx, a.db, a.cfg, p.database, time.Hour)
		check(err)
		owner, err := a.users.Owner(ctx)
		check(err)
		grants, err := identity.NewGrants(a.db, a.users, time.Hour, nil)
		check(err)
		token, err := grants.Issue(ctx, owner.ID, nil, "jellyfin", core.Device{ID: "tv"})
		check(err)
		raw, err := json.Marshal(doorReady{p.urls[0], tok.String(), token})
		check(err)
		check(os.WriteFile(ready+".new", raw, 0600))
		check(os.Rename(ready+".new", ready))
		<-ctx.Done()
		return
	}
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestJellyfinDoorLoss$", "-test.timeout=3m")
	cmd.Env = append(os.Environ(), "ETHER_TEST_DOOR_DIR="+dir, "ETHER_TEST_DOOR_SCHEMA="+p.database)
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	check(cmd.Start())
	defer func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}()
	var info doorReady
	until(t, "opening server", func() bool { raw, err := os.ReadFile(ready); return err == nil && json.Unmarshal(raw, &info) == nil })
	dirB := filepath.Join(dir, "b")
	_, err = clusterconfig.Join(ctx, clusterconfig.JoinOptions{DataDir: dirB, Token: info.Join})
	check(err)
	p.startMember(t, dirB, 1, true)
	b := p.apps[1]
	until(t, "second member", func() bool { nodes, err := b.cluster.Nodes(ctx); return err == nil && len(nodes) == 2 })
	until(t, "capable peer", func() bool { return b.playStore().Enabled() })
	time.Sleep(2300 * time.Millisecond)
	var door atomic.Pointer[url.URL]
	set := func(raw string) { u, err := url.Parse(raw); check(err); door.Store(u) }
	set(info.URL)
	proxy := httptest.NewServer(&httputil.ReverseProxy{Rewrite: func(r *httputil.ProxyRequest) { r.SetURL(door.Load()) }})
	defer proxy.Close()
	survivor := p.urls[1]
	p.urls = [2]string{proxy.URL, proxy.URL}
	app := &balancedApp{t: t, pair: p, header: http.Header{"Authorization": {fmt.Sprintf(`MediaBrowser Client="TV", DeviceId="tv", Token=%q`, info.Token)}}}
	guid := ids.RatingKeyGUID(p.title.Key)
	// Run each mode in its own cluster with one active device.
	hls := os.Getenv("ETHER_TEST_DOOR_FILE") == ""
	var plan struct {
		PlaySessionID string
		MediaSources  []struct{ ID, TranscodingURL string }
	}
	body := fmt.Sprintf(`{"IsPlayback":true,"EnableDirectPlay":%t,"EnableDirectStream":%t,"EnableTranscoding":true,"DeviceProfile":{"MaxStreamingBitrate":350000,"TranscodingProfiles":[{"Container":"ts","Type":"Video","VideoCodec":"h264","AudioCodec":"aac","Protocol":"hls","Context":"Streaming"}]}}`, !hls, !hls)
	raw := app.call("POST", "/jellyfin/Items/"+guid+"/PlaybackInfo", body)
	check(json.Unmarshal(raw, &plan))
	if plan.PlaySessionID == "" || len(plan.MediaSources) == 0 {
		t.Fatal("missing plan")
	}
	id := plan.PlaySessionID
	file := "/jellyfin/Videos/" + guid + "/stream?static=true&mediaSourceId=" + plan.MediaSources[0].ID + "&PlaySessionId=" + id
	var segments []string
	if hls {
		playlist := "/jellyfin" + plan.MediaSources[0].TranscodingURL
		for depth := 0; depth < 3 && len(segments) == 0; depth++ {
			base, err := url.Parse(playlist)
			check(err)
			list := string(app.call("GET", playlist, ""))
			for line := range strings.SplitSeq(list, "\n") {
				line = strings.TrimSpace(line)
				if line == "" || line[0] == '#' {
					continue
				}
				u, err := base.Parse(line)
				check(err)
				if strings.Contains(list, "#EXT-X-STREAM-INF") {
					playlist = u.RequestURI()
					break
				}
				segments = append(segments, u.RequestURI())
			}
		}
		if len(segments) < 6 {
			t.Fatalf("only %d segments", len(segments))
		}
	}
	read := func(n int) []byte {
		t.Helper()
		if hls {
			data := app.call("GET", segments[n], "")
			if len(data) < 188 || data[0] != 0x47 {
				t.Fatalf("invalid TS segment %d", n)
			}
			return data
		}
		offset := n * 65536
		got := app.call("GET", file, "", "Range", fmt.Sprintf("bytes=%d-%d", offset, offset+65535))
		if !bytes.Equal(got, p.media[offset:offset+65536]) {
			t.Fatalf("range %d mismatched", offset)
		}
		return got
	}
	read(0)
	read(1)
	before := read(2)
	t.Logf("HLS=%v session=%s opening pid=%d survivor=%d", hls, id, cmd.Process.Pid, os.Getpid())
	start := time.Now()
	check(cmd.Process.Kill())
	_ = cmd.Wait()
	time.Sleep(time.Second)
	set(survivor)
	after := read(3)
	t.Logf("first response after %v", time.Since(start))
	if hls {
		decode := exec.CommandContext(ctx, p.ffmpeg, "-v", "error", "-xerror", "-i", "pipe:0", "-f", "null", "-")
		decode.Stdin = bytes.NewReader(append(before, after...))
		if out, err := decode.CombinedOutput(); err != nil {
			t.Fatalf("decode %v %s", err, out)
		}
	}
	read(4)
	var owner string
	check(b.db.QueryRowContext(ctx, "SELECT node_id FROM plex_sessions WHERE id=? AND active=1", id).Scan(&owner))
	if owner != b.cluster.Self().ID {
		t.Fatal("registry did not move")
	}
	app.call("POST", "/jellyfin/Sessions/Playing/Stopped", fmt.Sprintf(`{"ItemId":%q,"PlaySessionId":%q,"PositionTicks":80000000}`, guid, id))
}
