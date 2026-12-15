package playback

import (
	"cmp"
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

func coveredSpanBytes(spans [][2]int64, lo, hi int64) int64 {
	var clamped [][2]int64
	for _, sp := range spans {
		a, b := max(sp[0], lo), min(sp[1], hi)
		if b > a {
			clamped = append(clamped, [2]int64{a, b})
		}
	}
	if len(clamped) == 0 {
		return 0
	}
	slices.SortFunc(clamped, func(a, b [2]int64) int {
		if c := cmp.Compare(a[0], b[0]); c != 0 {
			return c
		}
		return cmp.Compare(a[1], b[1])
	})
	var total int64
	curLo, curHi := clamped[0][0], clamped[0][1]
	for _, sp := range clamped[1:] {
		if sp[0] <= curHi {
			curHi = max(curHi, sp[1])
			continue
		}
		total += curHi - curLo
		curLo, curHi = sp[0], sp[1]
	}
	total += curHi - curLo
	return total
}

func TestOpeningWarmRunsForInteractiveExplicitPlay(t *testing.T) {
	for _, proto := range []core.Protocol{"plex", "jellyfin", "vela"} {
		t.Run(string(proto), func(t *testing.T) {
			rel := mkv("opening-"+string(proto), 20<<20, 10*time.Second)
			h := newHarness(t, []*fakeRelease{rel}, []string{rel.ID})
			caps := defaultCaps("client-" + string(proto))
			caps.Protocol = proto

			ps, err := h.m.Prepare(core.WithExplicitPlay(t.Context()), owner, movieKey, caps)
			if err != nil {
				t.Fatalf("Prepare(%s): %v", proto, err)
			}
			g := h.m.lookup(ps.ID).current()
			wantHi := g.openingWarmSpan()
			if wantHi < openingWarmMinBytes || wantHi > openingWarmMaxBytes {
				t.Fatalf("openingWarmSpan = %d, want in [%d, %d]", wantHi, openingWarmMinBytes, openingWarmMaxBytes)
			}

			src := h.engine.sources[len(h.engine.sources)-1]
			deadline := time.Now().Add(5 * time.Second)
			for {
				if covered := coveredSpanBytes(src.readSpans(), 0, wantHi); covered >= wantHi {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("%s: opening warm covered %d of %d bytes (spans=%v)", proto, coveredSpanBytes(src.readSpans(), 0, wantHi), wantHi, src.readSpans())
				}
				time.Sleep(10 * time.Millisecond)
			}
		})
	}
}

func TestOpeningWarmSkipsNonInteractiveAndSmallFixtures(t *testing.T) {
	explicit := core.WithExplicitPlay(context.Background())
	cases := []struct {
		name string
		size int64
		ctx  context.Context
		caps core.ClientCaps
	}{
		{name: "download", size: 20 << 20, ctx: explicit, caps: core.ClientCaps{ClientID: "c1", Protocol: "plex", Download: true}},
		{name: "original download", size: 20 << 20, ctx: explicit, caps: core.ClientCaps{ClientID: "c2", Protocol: "vela", OriginalDownload: true}},
		{name: "broadcast", size: 20 << 20, ctx: explicit, caps: core.ClientCaps{ClientID: "c3", Protocol: "plex", BroadcastBitrateKbps: 8000}},
		{name: "disc navigation", size: 20 << 20, ctx: core.WithDiscNavigation(explicit), caps: core.ClientCaps{ClientID: "c4", Protocol: "vela"}},
		{name: "not explicit", size: 20 << 20, ctx: context.Background(), caps: core.ClientCaps{ClientID: "c5", Protocol: "plex"}},
		{name: "small fixture", size: 512 << 10, ctx: explicit, caps: core.ClientCaps{ClientID: "c6", Protocol: "plex"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rel := mkv("skip", tc.size, 30*time.Second)
			h := newHarness(t, []*fakeRelease{rel}, []string{rel.ID})
			ps, err := h.m.Prepare(tc.ctx, owner, movieKey, tc.caps)
			if err != nil {
				t.Fatalf("Prepare(%s): %v", tc.name, err)
			}
			g := h.m.lookup(ps.ID).current()
			<-g.indexReady
			time.Sleep(30 * time.Millisecond)
			src := h.engine.sources[len(h.engine.sources)-1]
			for _, sp := range src.readSpans() {
				if sp[0] == 0 && sp[1]-sp[0] >= openingWarmMinBytes {
					t.Fatalf("%s: unexpected opening warm read span %v", tc.name, sp)
				}
			}
			if tc.size <= openingWarmMinFileSize && g.openingWarmSpan() != 0 {
				t.Fatalf("%s: openingWarmSpan = %d, want 0", tc.name, g.openingWarmSpan())
			}
		})
	}

	t.Run("warm extras context", func(t *testing.T) {
		rel := mkv("extras", 20<<20, 30*time.Second)
		h := newHarness(t, []*fakeRelease{rel}, []string{rel.ID})
		ps := h.prepare(owner, movieKey, "extras")
		g := h.m.lookup(ps.ID).current()
		<-g.indexReady
		src := h.engine.sources[len(h.engine.sources)-1]
		before := len(src.readSpans())

		g.mu.Lock()
		g.needOpeningWarm = true
		g.mu.Unlock()
		h.m.startGenerationFills(core.WithWarmExtras(core.WithExplicitPlay(g.ctx)), g)
		time.Sleep(30 * time.Millisecond)
		if after := len(src.readSpans()); after != before {
			t.Fatalf("warm extras ran opening warm: spans=%v", src.readSpans()[before:])
		}
	})
}

type blockingOpeningSource struct {
	*fakeSource
	blockUntil int64
	started    chan struct{}
	startOnce  sync.Once
	cancelled  atomic.Int32
}

func (s *blockingOpeningSource) ReadAtContext(ctx context.Context, p []byte, off int64) (int, error) {
	if off < s.blockUntil && len(p) >= warmPartBytes {
		s.startOnce.Do(func() { close(s.started) })
		<-ctx.Done()
		s.cancelled.Add(1)
		return 0, ctx.Err()
	}
	return s.fakeSource.ReadAt(p, off)
}

func TestOpeningWarmCancelledBySeekWarmInput(t *testing.T) {
	rel := mkv("cancel-open", 200<<20, 100*time.Second)
	h := newHarness(t, []*fakeRelease{rel}, []string{rel.ID})
	ps := h.prepare(owner, movieKey, "cancel-open")
	g := h.m.lookup(ps.ID).current()
	<-g.indexReady

	bs := &blockingOpeningSource{
		fakeSource: h.engine.sources[len(h.engine.sources)-1],
		blockUntil: openingWarmMaxBytes,
		started:    make(chan struct{}),
	}
	g.src = bs

	h.m.warmGenerationOpening(g)
	select {
	case <-bs.started:
	case <-time.After(2 * time.Second):
		t.Fatal("opening warm did not start")
	}

	// A resume seek warm far from offset 0 must cancel the opening warm.
	h.m.WarmInput(h.m.urlFor(g), 60*time.Second, 70*time.Second)
	deadline := time.Now().Add(2 * time.Second)
	for bs.cancelled.Load() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("WarmInput for seek did not cancel opening warm")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
