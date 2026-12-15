package debrid

import (
	"bytes"
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

func TestSideReadNonDirectPlayTailPreservesReadAhead(t *testing.T) {
	const size = 16 << 20
	r := newEngineRig(t, size, -1)
	cfg := r.svc.Config()
	cfg.ReadAheadChunks = -1
	r.svc.UpdateConfig(cfg)

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	src, err := r.eng.Open(ctx, r.rel.ID, r.pl)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	s := src.(*httpSource)

	head := make([]byte, 4096)
	if n, err := s.ReadAtConcurrentContext(ctx, head, 0); err != nil || n != len(head) || !bytes.Equal(head, r.media.data[:len(head)]) {
		t.Fatalf("head read: n=%d err=%v", n, err)
	}
	s.mu.Lock()
	epoch := s.raCtx
	lastBefore := s.last
	s.mu.Unlock()

	// Probe the pinned EOF tail (e.g. MKV Cues) via non-DirectPlay loopback.
	// Use a 2-block offset before EOF so freshRunBlocks would span >1 block if uncapped.
	tailOff := int64(size - 2*testBlock)
	beforeReqs := len(mediaRanges(r.media))
	tail := make([]byte, 4096)
	if n, err := s.ReadAtConcurrentContext(ctx, tail, tailOff); err != nil || n != len(tail) || !bytes.Equal(tail, r.media.data[tailOff:tailOff+int64(len(tail))]) {
		t.Fatalf("tail read: n=%d err=%v", n, err)
	}

	s.mu.Lock()
	epochAfter := s.raCtx
	lastAfter := s.last
	s.mu.Unlock()
	if epoch.Err() != nil || epochAfter != epoch {
		t.Fatalf("non-DirectPlay tail side-read cancelled read-ahead epoch (err=%v same=%v)", epoch.Err(), epochAfter == epoch)
	}
	if lastAfter != lastBefore {
		t.Fatalf("non-DirectPlay tail side-read moved s.last from %d to %d", lastBefore, lastAfter)
	}

	ranges := mediaRanges(r.media)[beforeReqs:]
	wantRange := fmt.Sprintf("bytes=%d-%d", tailOff, tailOff+testBlock-1)
	if len(ranges) != 1 || ranges[0] != wantRange {
		t.Fatalf("tail side-read ranges = %v, want [%s] (capped to requested block, not freshRunBlocks)", ranges, wantRange)
	}
}

func TestSideReadNonDirectPlayHeadPreservesReadAhead(t *testing.T) {
	const size = 16 << 20
	r := newEngineRig(t, size, -1)
	cfg := r.svc.Config()
	cfg.ReadAheadChunks = -1
	r.svc.UpdateConfig(cfg)

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	src, err := r.eng.Open(ctx, r.rel.ID, r.pl)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	s := src.(*httpSource)

	const midOff = int64(8 << 20)
	mid := make([]byte, 4096)
	if n, err := s.ReadAtConcurrentContext(ctx, mid, midOff); err != nil || n != len(mid) || !bytes.Equal(mid, r.media.data[midOff:midOff+int64(len(mid))]) {
		t.Fatalf("mid read: n=%d err=%v", n, err)
	}
	s.mu.Lock()
	epoch := s.raCtx
	lastBefore := s.last
	s.mu.Unlock()

	beforeReqs := len(mediaRanges(r.media))
	head := make([]byte, 4096)
	if n, err := s.ReadAtConcurrentContext(ctx, head, 0); err != nil || n != len(head) || !bytes.Equal(head, r.media.data[:len(head)]) {
		t.Fatalf("head side-read: n=%d err=%v", n, err)
	}

	s.mu.Lock()
	epochAfter := s.raCtx
	lastAfter := s.last
	s.mu.Unlock()
	if epoch.Err() != nil || epochAfter != epoch {
		t.Fatalf("non-DirectPlay head side-read cancelled read-ahead epoch (err=%v same=%v)", epoch.Err(), epochAfter == epoch)
	}
	if lastAfter != lastBefore {
		t.Fatalf("non-DirectPlay head side-read moved s.last from %d to %d", lastBefore, lastAfter)
	}
	ranges := mediaRanges(r.media)[beforeReqs:]
	wantRange := fmt.Sprintf("bytes=0-%d", testBlock-1)
	if len(ranges) != 1 || ranges[0] != wantRange {
		t.Fatalf("head side-read ranges = %v, want [%s]", ranges, wantRange)
	}
}

func TestSideReadNonPinnedMidFileStillTriggersSeek(t *testing.T) {
	const size = 16 << 20
	r := newEngineRig(t, size, -1)
	cfg := r.svc.Config()
	cfg.ReadAheadChunks = -1
	r.svc.UpdateConfig(cfg)

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	src, err := r.eng.Open(ctx, r.rel.ID, r.pl)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	s := src.(*httpSource)

	head := make([]byte, 4096)
	if n, err := s.ReadAtConcurrentContext(ctx, head, 0); err != nil || n != len(head) {
		t.Fatalf("head read: n=%d err=%v", n, err)
	}
	s.mu.Lock()
	epoch := s.raCtx
	s.mu.Unlock()

	const midOff = int64(8 << 20)
	beforeReqs := len(mediaRanges(r.media))
	mid := make([]byte, 4096)
	if n, err := s.ReadAtConcurrentContext(ctx, mid, midOff); err != nil || n != len(mid) || !bytes.Equal(mid, r.media.data[midOff:midOff+int64(len(mid))]) {
		t.Fatalf("mid seek read: n=%d err=%v", n, err)
	}

	s.mu.Lock()
	epochAfter := s.raCtx
	lastAfter := s.last
	s.mu.Unlock()
	if epoch.Err() == nil || epochAfter == epoch {
		t.Fatalf("mid-file seek did not retire previous epoch (err=%v same=%v)", epoch.Err(), epochAfter == epoch)
	}
	if wantLast := midOff / testBlock; lastAfter != wantLast {
		t.Fatalf("mid-file seek s.last = %d, want %d", lastAfter, wantLast)
	}
	ranges := mediaRanges(r.media)[beforeReqs:]
	wantRange := fmt.Sprintf("bytes=%d-%d", midOff, midOff+freshRunBlocks*testBlock-1)
	if len(ranges) != 1 || ranges[0] != wantRange {
		t.Fatalf("mid-file seek ranges = %v, want [%s]", ranges, wantRange)
	}
}

func TestSideReadDirectPlayCachedModePreservesReadAhead(t *testing.T) {
	const size = 16 << 20
	r := newEngineRig(t, size, -1)
	cfg := r.svc.Config()
	cfg.ReadAheadChunks = -1
	r.svc.UpdateConfig(cfg)

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	src, err := r.eng.Open(ctx, r.rel.ID, r.pl)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	s := src.(*httpSource)

	if _, err := s.ReadAtContext(ctx, make([]byte, 4096), 0); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	epoch := s.raCtx
	lastBefore := s.last
	s.mu.Unlock()

	directCtx := core.WithDirectSeekRead(ctx, core.DirectSeekRead{
		Span:   func(int64) (int64, int64) { return 0, 0 },
		Length: 512 << 10,
	})
	tailOff := int64(size - testBlock)
	buf := make([]byte, 4096)
	if n, err := s.ReadAtContext(directCtx, buf, tailOff); err != nil || n != len(buf) || !bytes.Equal(buf, r.media.data[tailOff:tailOff+int64(len(buf))]) {
		t.Fatalf("cached direct-play tail probe: n=%d err=%v", n, err)
	}

	s.mu.Lock()
	epochAfter := s.raCtx
	lastAfter := s.last
	s.mu.Unlock()
	if epoch.Err() != nil || epochAfter != epoch {
		t.Fatalf("cached direct-play tail side-read cancelled read-ahead epoch")
	}
	if lastAfter != lastBefore {
		t.Fatalf("cached direct-play tail side-read moved s.last from %d to %d", lastBefore, lastAfter)
	}
}
