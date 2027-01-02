package debrid

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

func allowSpread(e *Engine, on bool) {
	cfg := e.svc.Config()
	cfg.Providers[0].SpreadPlays = on
	e.svc.UpdateConfig(cfg)
}

// neighbour opens another title on the same server, as if its playback had
// needed peak connections at once some time ago.
func neighbour(t *testing.T, e *Engine, raw []byte, id, addr string, peak int, ago time.Duration) *remoteFile {
	t.Helper()
	src, err := e.Open(context.Background(), id, raw)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { src.Close() })
	f := src.(*httpSource).f
	f.mu.Lock()
	f.use = hostUse{addr: addr, at: e.now().Add(-ago), peak: peak}
	f.mu.Unlock()
	return f
}

func TestSpreadPlay(t *testing.T) {
	for _, tc := range []struct {
		name     string
		off      bool
		peak     int
		ago      time.Duration
		playing  bool // somebody already plays this title
		refuses  bool // the other server does not serve the link
		bothFull bool
		moves    bool
	}{
		{name: "busy server", peak: 4, moves: true},
		{name: "option off", off: true, peak: 4},
		{name: "connection to spare", peak: 3},
		{name: "other title stopped reading", peak: 4, ago: spreadWindow + time.Second},
		{name: "already playing", peak: 4, playing: true},
		{name: "other server refuses", peak: 4, refuses: true},
		{name: "other server is busy too", peak: 4, bothFull: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, f, raw, own, _, src := rerouteWaveFixture(t, "spread")
			allowSpread(e, !tc.off)
			quiet := newMediaServer(t, 4<<20)
			if !tc.refuses {
				quiet.issue(payloadToken(t, raw))
			}
			recordFreshestFirst(e, []*mediaServer{quiet})
			neighbour(t, e, raw, "neighbour", dialAddr(own), tc.peak, tc.ago)
			if tc.bothFull {
				neighbour(t, e, raw, "second-neighbour", dialAddr(quiet.URL), 4, 0)
			}
			if tc.playing {
				f.mu.Lock()
				f.use = hostUse{addr: dialAddr(own), at: e.now(), peak: 1}
				f.mu.Unlock()
			}
			if done := f.spreadPlay(); done != nil {
				<-done
			}
			want := own
			if tc.moves {
				want = quiet.URL
			}
			if p, _ := f.payload(); dialAddr(p.URL) != dialAddr(want) || p.OnReplayEdge != tc.moves {
				t.Fatalf("server = %s, replay %v, want %s", dialAddr(p.URL), p.OnReplayEdge, dialAddr(want))
			}
			if tc.bothFull && quiet.requests.Load() != 0 {
				t.Fatal("asked a server that is just as busy")
			}
			f.mu.Lock()
			searching, stop := f.discovering, f.huntCancel
			f.mu.Unlock()
			if searching || stop != nil || len(f.rerouteSem) != 0 {
				t.Fatal("the search still blocks a recovery")
			}
			buf := make([]byte, testBlock)
			readBlock(t, src.(readAtContexter), buf, 1<<20)
			if !bytes.Equal(buf, quiet.data[1<<20:1<<20+testBlock]) {
				t.Fatal("wrong bytes")
			}
		})
	}
}

func TestSpreadPlayStartsWithPlay(t *testing.T) {
	e, f, raw, own, _, _ := rerouteWaveFixture(t, "spread-open")
	allowSpread(e, true)
	quiet := newMediaServer(t, 4<<20)
	quiet.issue(payloadToken(t, raw))
	recordFreshestFirst(e, []*mediaServer{quiet})
	neighbour(t, e, raw, "neighbour", dialAddr(own), 4, 0)

	src, err := e.Open(context.Background(), "spread-open", raw)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	if p, _ := f.payload(); p.URL != own || len(f.rerouteSem) != 0 {
		t.Fatal("a title nobody pressed Play on looked for another server")
	}
	played, err := e.Open(core.WithExplicitPlay(context.Background()), "spread-open", raw)
	if err != nil {
		t.Fatal(err)
	}
	defer played.Close()
	if !waitUntil(5*time.Second, func() bool {
		p, _ := f.payload()
		return dialAddr(p.URL) == dialAddr(quiet.URL)
	}) {
		t.Fatal("Play stayed on the busy server")
	}
}

func TestPlaybackReadsCountOnTheirServer(t *testing.T) {
	e, f, _, own, _, src := rerouteWaveFixture(t, "spread-count")
	rc, buf := src.(readAtContexter), make([]byte, testBlock)
	readBlock(t, rc, buf, 0)
	if load := e.hostLoad(nil); len(load) != 0 {
		t.Fatalf("counted with the option off: %v", load)
	}
	allowSpread(e, true)
	readBlock(t, rc, buf, 1<<20)
	if load := e.hostLoad(nil); load[dialAddr(own)] < 1 {
		t.Fatalf("playback read not counted: %v", load)
	}
	if load := e.hostLoad(f); len(load) != 0 {
		t.Fatalf("a title counts against itself: %v", load)
	}
}
