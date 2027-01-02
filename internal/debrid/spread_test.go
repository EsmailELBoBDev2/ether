package debrid

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

// holdServer takes n connections to a server, as other titles would.
func holdServer(t *testing.T, e *Engine, addr string, n int) []func() {
	t.Helper()
	var held []func()
	for range n {
		release, ok := e.gate.tryAcquire(addr)
		if !ok {
			t.Fatal("no connection left to hold")
		}
		t.Cleanup(release)
		held = append(held, release)
	}
	return held
}

// pressPlay opens the fixture's title again the way Play does.
func pressPlay(t *testing.T, e *Engine, title string, raw []byte) readAtContexter {
	t.Helper()
	src, err := e.Open(core.WithExplicitPlay(context.Background()), title, raw)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { src.Close() })
	return src.(readAtContexter)
}

func searchEnded(t *testing.T, f *remoteFile) {
	t.Helper()
	if !waitUntil(5*time.Second, func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return !f.discovering
	}) {
		t.Fatal("the search never ended")
	}
}

func TestSpreadPlay(t *testing.T) {
	const wait = 400 * time.Millisecond // until the title's own server has a connection
	for _, tc := range []struct {
		name     string
		off      bool
		held     int
		pressed  bool
		refuses  bool // the other server does not serve the link
		bothFull bool
		moves    bool
	}{
		{name: "full server", held: defaultHostConnections, pressed: true, moves: true},
		{name: "option off", off: true, held: defaultHostConnections, pressed: true},
		{name: "one connection free", held: defaultHostConnections - 1, pressed: true},
		{name: "nobody pressed Play", held: defaultHostConnections},
		{name: "other server refuses", held: defaultHostConnections, pressed: true, refuses: true},
		{name: "other server is full too", held: defaultHostConnections, pressed: true, bothFull: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, f, raw, own, _, src := rerouteWaveFixture(t, "spread")
			cfg := e.svc.Config()
			cfg.Providers[0].SpreadPlays = !tc.off
			e.svc.UpdateConfig(cfg)
			quiet := newMediaServer(t, 4<<20)
			if !tc.refuses {
				quiet.issue(payloadToken(t, raw))
			}
			recordFreshestFirst(e, []*mediaServer{quiet})
			reader := src.(readAtContexter)
			if tc.pressed {
				reader = pressPlay(t, e, "spread", raw)
			}
			held := holdServer(t, e, dialAddr(own), tc.held)
			if tc.bothFull {
				holdServer(t, e, dialAddr(quiet.URL), defaultHostConnections)
			}
			if !tc.moves { // the read has to be served by its own server in the end
				free := time.AfterFunc(wait, held[0])
				defer free.Stop()
			}
			buf := make([]byte, testBlock)
			readBlock(t, reader, buf, 1<<20)
			if !bytes.Equal(buf, quiet.data[1<<20:1<<20+testBlock]) {
				t.Fatal("wrong bytes")
			}
			f.mu.Lock()
			s := f.spread
			f.mu.Unlock()
			searchEnded(t, f)
			want := own
			if tc.moves {
				want = quiet.URL
			}
			if p, _ := f.payload(); dialAddr(p.URL) != dialAddr(want) || p.OnReplayEdge != tc.moves {
				t.Fatalf("server = %s, replay %v, want %s", dialAddr(p.URL), p.OnReplayEdge, dialAddr(want))
			}
			if !tc.moves && !tc.refuses && quiet.requests.Load() != 0 {
				t.Fatal("tested another server without a reason")
			}
			f.mu.Lock()
			searching, stop := f.discovering, f.huntCancel
			f.mu.Unlock()
			if s != nil && (searching || stop != nil || len(f.rerouteSem) != 0) {
				t.Fatal("the search still blocks a recovery")
			}
		})
	}
}

// A title its own server already serves stays there when that server fills up.
func TestSpreadPlayLeavesAServedTitle(t *testing.T) {
	e, f, raw, own, _, _ := rerouteWaveFixture(t, "spread-served")
	cfg := e.svc.Config()
	cfg.Providers[0].SpreadPlays = true
	e.svc.UpdateConfig(cfg)
	quiet := newMediaServer(t, 4<<20)
	quiet.issue(payloadToken(t, raw))
	recordFreshestFirst(e, []*mediaServer{quiet})
	reader, buf := pressPlay(t, e, "spread-served", raw), make([]byte, testBlock)
	readBlock(t, reader, buf, 1<<20)
	held := holdServer(t, e, dialAddr(own), defaultHostConnections)
	free := time.AfterFunc(400*time.Millisecond, held[0])
	defer free.Stop()
	readBlock(t, reader, buf, 3<<20)
	if p, _ := f.payload(); p.URL != own || quiet.requests.Load() != 0 {
		t.Fatalf("server = %s, %d tests of another one", dialAddr(p.URL), quiet.requests.Load())
	}
}

// Broken servers do not end the search: it goes on to the next one while the
// title still queues for its own.
func TestSpreadPlayTriesTheNextServers(t *testing.T) {
	e, f, raw, own, _, _ := rerouteWaveFixture(t, "spread-next")
	cfg := e.svc.Config()
	cfg.Providers[0].SpreadPlays = true
	e.svc.UpdateConfig(cfg)
	token, hold := payloadToken(t, raw), make(chan struct{})
	refuses, hangs, alsoRefuses, works := newMediaServer(t, 4<<20), newMediaServer(t, 4<<20), newMediaServer(t, 4<<20), newMediaServer(t, 4<<20)
	hangs.issue(token)
	hangs.gate[token+"|"+probeRangeAt(0)] = hold
	defer close(hold)
	works.issue(token)
	recordFreshestFirst(e, []*mediaServer{refuses, hangs, alsoRefuses, works})
	reader := pressPlay(t, e, "spread-next", raw)
	holdServer(t, e, dialAddr(own), defaultHostConnections)
	readBlock(t, reader, make([]byte, testBlock), 1<<20)
	if p, _ := f.payload(); dialAddr(p.URL) != dialAddr(works.URL) {
		t.Fatalf("server = %s, want the last one, %s", dialAddr(p.URL), dialAddr(works.URL))
	}
	for i, m := range []*mediaServer{refuses, hangs, alsoRefuses} {
		if m.requests.Load() == 0 {
			t.Errorf("server %d was not tested", i)
		}
	}
}

// The viewer gives up while the title queues: nothing keeps searching.
func TestSpreadPlayEndsWithItsReads(t *testing.T) {
	e, f, raw, own, _, _ := rerouteWaveFixture(t, "spread-left")
	cfg := e.svc.Config()
	cfg.Providers[0].SpreadPlays = true
	e.svc.UpdateConfig(cfg)
	quiet, token, hold := newMediaServer(t, 4<<20), payloadToken(t, raw), make(chan struct{})
	quiet.issue(token)
	quiet.gate[token+"|"+probeRangeAt(0)] = hold
	defer close(hold)
	recordFreshestFirst(e, []*mediaServer{quiet})
	reader := pressPlay(t, e, "spread-left", raw)
	holdServer(t, e, dialAddr(own), defaultHostConnections)
	ctx, leave := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer leave()
	if _, err := reader.ReadAtContext(ctx, make([]byte, testBlock), 1<<20); err == nil {
		t.Fatal("read from a full server")
	}
	searchEnded(t, f)
	if p, _ := f.payload(); p.URL != own {
		t.Fatalf("moved to %s with nobody waiting", dialAddr(p.URL))
	}
}

// Its own server has a connection before the quieter one passed its test: the
// title plays from there and stays.
func TestSpreadPlayStaysOnceItsServerIsFree(t *testing.T) {
	e, f, raw, own, _, _ := rerouteWaveFixture(t, "spread-freed")
	cfg := e.svc.Config()
	cfg.Providers[0].SpreadPlays = true
	e.svc.UpdateConfig(cfg)
	quiet, token, hold := newMediaServer(t, 4<<20), payloadToken(t, raw), make(chan struct{})
	quiet.issue(token)
	quiet.gate[token+"|"+probeRangeAt(0)] = hold
	defer close(hold)
	recordFreshestFirst(e, []*mediaServer{quiet})
	reader := pressPlay(t, e, "spread-freed", raw)
	held := holdServer(t, e, dialAddr(own), defaultHostConnections)
	tested := make(chan bool, 1)
	go func() {
		tested <- waitUntil(time.Second, func() bool { return quiet.requests.Load() > 0 })
		held[0]()
	}()
	readBlock(t, reader, make([]byte, testBlock), 1<<20)
	if !<-tested {
		t.Fatal("the quieter server was never tested")
	}
	searchEnded(t, f)
	if p, _ := f.payload(); p.URL != own || p.OnReplayEdge {
		t.Fatalf("moved to %s although its own server was free first", dialAddr(p.URL))
	}
}
