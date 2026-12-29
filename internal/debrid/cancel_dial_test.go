package debrid

import (
	"context"
	"testing"
	"testing/synctest"
)

type huntWaitContext struct {
	context.Context
	resume chan struct{}
}

func (c huntWaitContext) Value(key any) any {
	if _, ok := key.(capWaitKey); ok {
		<-c.resume
	}
	return c.Context.Value(key)
}

func TestHuntCancelledDialCannotAbsorbNextGrant(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newConnCap(1)
		const addr = "home.invalid:443"
		if err := c.acquire(t.Context(), addr); err != nil {
			t.Fatal(err)
		}
		// Pause at the wait-accounting lookup after cancellation is observed.
		resume := make(chan struct{})
		ctx, cancel := context.WithCancel(t.Context())
		first := huntWaitContext{ctx, resume}
		gone := make(chan error, 1)
		go func() { gone <- c.acquire(first, addr) }()
		synctest.Wait()
		cancel()
		synctest.Wait()
		c.release(addr)
		second, stop := context.WithCancel(t.Context())
		defer stop()
		next := make(chan error, 1)
		go func() { next <- c.acquire(second, addr) }()
		synctest.Wait()
		close(resume)
		if err := <-gone; err != context.Canceled {
			t.Fatalf("first dial: %v", err)
		}
		synctest.Wait()
		select {
		case err := <-next:
			if err != nil {
				t.Fatal(err)
			}
			c.release(addr)
		default:
			stop()
			<-next
			t.Fatalf("next dial stranded with no sockets open, cap counts %d", c.open[addr])
		}
	})
}
