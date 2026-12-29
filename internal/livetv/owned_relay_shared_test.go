package livetv

import (
	"context"
	"fmt"
	"io"
	"testing"
	"testing/synctest"
	"time"
)

func TestTwoReadersReplaceFailedTap(t *testing.T) {
	for _, limit := range []int{0, 1} {
		t.Run(fmt.Sprintf("limit%d", limit), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var r tapRegistry
				var s Service
				grant := func() *inputGrant {
					return &inputGrant{ctx: t.Context(), steady: true, reserve: 12 * time.Second, lead: 4 * time.Second}
				}
				a, b := grant(), grant()
				old, _, err := r.acquire("channel", "provider", limit, a)
				if err != nil {
					t.Fatal(err)
				}
				if other, created, err := r.acquire("channel", "provider", limit, b); err != nil || created || other != old {
					t.Fatal("readers did not share the input")
				}
				old.ctx, old.cancel = context.WithCancel(t.Context())
				defer old.cancel()
				// One indexed packet per full picture, two seconds apart.
				feed := func(tap *upstreamTap, first, last int) {
					tap.mu.Lock()
					defer tap.mu.Unlock()
					tap.ts = newTSSplicer()
					for n := first; n <= last; n++ {
						off := int64(len(tap.ring))
						tap.ring = append(tap.ring, make([]byte, tsPacket)...)
						tap.ring[off] = byte(n)
						tap.ts.clock = int64(n-first) * 2 * tsClockHz
						tap.marks = append(tap.marks, tsMark{off: off, entry: off, key: true, clock: tap.ts.clock})
					}
					tap.written = int64(len(tap.ring))
					tap.lastData = time.Now()
				}
				read := func(tap *upstreamTap, off int64, want int) int64 {
					var pkt [tsPacket]byte
					n, next, err := tap.read(t.Context(), off, pkt[:])
					if err != nil || n != len(pkt) || int(pkt[0]) != want {
						t.Fatalf("picture %d after %d, bytes=%d err=%v", pkt[0], want-1, n, err)
					}
					return next
				}
				feed(old, 1, 35)
				var left, right int64
				for n := 1; n <= 35; n++ {
					left = read(old, left, n)
					if n < 35 {
						right = read(old, right, n)
					}
				}
				time.Sleep(20 * time.Second)
				// The last reconnect failed. The pump is waiting for its next attempt.
				old.failures = tapFailAfter
				go func() {
					_, err := s.reconnectTap(old, "", io.EOF, tapStallDecision{})
					old.close(err)
				}()
				synctest.Wait()
				if !old.failed {
					t.Fatal("failure was not published")
				}
				if joined, err := r.canJoinOrOpen("channel", "provider", limit); joined || err != nil {
					t.Errorf("failed tap offered as live: %v %v", joined, err)
				}
				// Neither viewer has released its old grant. Only one may open the
				// replacement, and the other must wait for that same connection.
				type result struct {
					tap     *upstreamTap
					created bool
					err     error
					g       *inputGrant
				}
				done := make(chan result, 2)
				start := time.Now()
				for range 2 {
					go func() {
						g := grant()
						tap, created, err := r.acquire("channel", "provider", limit, g)
						if created {
							select {
							case <-old.closedDone:
							default:
								t.Error("overlapping opens")
							}
							time.Sleep(100 * time.Millisecond)
							feed(tap, 36, 37)
							close(tap.ready)
						} else if tap != nil && tap != old {
							<-tap.ready
						}
						done <- result{tap, created, err, g}
					}()
				}
				one, two := <-done, <-done
				if one.err != nil || two.err != nil || one.tap != two.tap || r.open("provider") != 1 {
					t.Fatalf("replacement: %v %v, %d open", one.err, two.err, r.open("provider"))
				}
				read(old, right, 35) // A slower reader can still drain good media.
				for _, v := range []result{one, two} {
					v.tap.mu.Lock()
					off := v.tap.joinLocked(v.g, "")
					v.tap.mu.Unlock()
					read(v.tap, read(v.tap, off, 36), 37)
					r.release(v.g)
				}
				if one.created == two.created || time.Since(start) != 100*time.Millisecond {
					t.Fatalf("opens %t/%t, waited %v", one.created, two.created, time.Since(start))
				}
				r.release(a)
				r.release(b)
			})
		})
	}
}
