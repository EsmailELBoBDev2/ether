package usenet

import (
	"context"
	"fmt"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
)

// Two slow logins already have slots when a different check hands six
// connections to a queued check. They still get a second for their replies.
func TestSlowLoginBesideSilentHandoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := stallTestProvider("a", false)
		p.Connections = 10
		s := &silentArticleServer{bodies: map[string]int{}}
		dial := s.dial(t)
		start := time.Now()
		f := newFetcher(t, []config.UsenetProvider{p}, Options{MinIdle: -1, KeepAlive: -1, Retries: -1, DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			if time.Since(start) == 500*time.Millisecond {
				time.Sleep(700 * time.Millisecond)
			}
			return dial(ctx, network, addr)
		}})
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var wg sync.WaitGroup
		silent := func(prefix string, n int) {
			ids := make([]string, n)
			for i := range ids {
				ids[i] = fmt.Sprintf("slow%s%d@x", prefix, i)
			}
			wg.Go(func() {
				_ = f.StatStream(ctx, ids, func(string, bool) bool { t.Error("silent article answered"); return true })
			})
			synctest.Wait()
		}
		silent("a", 7)
		time.Sleep(500 * time.Millisecond)
		var asks atomic.Int32
		b := core.WithSourceProgress(ctx, &core.SourceProgress{Asked: func() { asks.Add(1) }})
		done := make(chan error, 1)
		var answers int
		wg.Go(func() {
			done <- f.StatStream(b, []string{"late1@x", "late2@x"}, func(_ string, ok bool) bool {
				if ok {
					answers++
				}
				return true
			})
		})
		synctest.Wait()
		time.Sleep(300 * time.Millisecond)
		silent("c", 9)
		err := <-done
		cancel()
		wg.Wait()
		if err != nil || answers != 2 || asks.Load() != 2 {
			t.Fatalf("after %v: %d answers, %d attempts, %v", time.Since(start), answers, asks.Load(), err)
		}
	})
}
