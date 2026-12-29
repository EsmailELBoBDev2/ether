package app

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

// slowDatabase answers after a quarter of a second, and opens a connection with six
// answers. A question that is given up takes its connection with it.
type slowDatabase struct {
	halt    time.Time // it answers nobody before
	refused bool
	open    bool
}

func (d *slowDatabase) ping(ctx context.Context) error {
	if d.refused {
		d.open = false
		return errors.New("connection refused")
	}
	need := 250 * time.Millisecond
	if !d.open {
		need *= 7
	}
	select {
	case <-time.After(max(time.Until(d.halt), 0) + need):
		d.open = true
		return nil
	case <-ctx.Done():
		d.open = false
		return ctx.Err()
	}
}

func watched(t *testing.T, d *slowDatabase, steps func(reachable *bool)) {
	synctest.Test(t, func(t *testing.T) {
		ctx, stop := context.WithCancel(t.Context())
		reachable, done := true, make(chan struct{})
		go func() {
			defer close(done)
			watchDatabase(ctx, d.ping, func(err error) { reachable = err == nil })
		}()
		steps(&reachable)
		stop()
		<-done
	})
}

// A slow database that halts for a moment stays within reach.
func TestASlowDatabaseIsBackAfterAHalt(t *testing.T) {
	d := &slowDatabase{open: true}
	watched(t, d, func(reachable *bool) {
		time.Sleep(10*time.Second + time.Millisecond)
		d.halt = time.Now().Add(1100 * time.Millisecond)
		for range 60 {
			time.Sleep(time.Second)
			synctest.Wait()
			if !*reachable {
				t.Fatal("a halt of a second counts as an outage")
			}
		}
		// After a real outage, too, it is found again.
		d.halt = time.Now().Add(30 * time.Second)
		time.Sleep(29 * time.Second)
		synctest.Wait()
		if *reachable {
			t.Fatal("the outage isn't seen")
		}
		time.Sleep(11 * time.Second)
		synctest.Wait()
		if !*reachable {
			t.Fatal("it answers for ten seconds and counts as gone")
		}
	})
}

// A database that says nothing, or refuses, is out of reach after three seconds.
func TestADatabaseThatIsGoneIsSeenSoon(t *testing.T) {
	for name, gone := range map[string]func(*slowDatabase){
		"silent":  func(d *slowDatabase) { d.halt = time.Now().Add(time.Hour) },
		"refused": func(d *slowDatabase) { d.refused = true },
	} {
		d := &slowDatabase{open: true}
		watched(t, d, func(reachable *bool) {
			time.Sleep(10*time.Second + time.Millisecond)
			gone(d)
			time.Sleep(4 * time.Second)
			synctest.Wait()
			if *reachable {
				t.Errorf("%s: not seen after four seconds", name)
			}
		})
	}
}
