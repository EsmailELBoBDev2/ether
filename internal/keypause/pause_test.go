package keypause

import (
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

func TestRefusalBackoffAndServerWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var p Pauses
		k := For("key")
		ctx := t.Context()
		auth, limit := errors.New("refused"), errors.New("wait")
		sent := time.Now()
		time.Sleep(time.Second)
		for _, minutes := range []time.Duration{5, 10, 20, 30, 30} {
			p.Refused(k, auth)
			p.Accepted(k, sent)
			time.Sleep(minutes*time.Minute - time.Second)
			if err := p.Check(ctx, k); err != auth {
				t.Fatalf("before %d minutes: %v", minutes, err)
			}
			time.Sleep(time.Second)
			if err := p.Check(ctx, k); err != nil {
				t.Fatalf("after %d minutes: %v", minutes, err)
			}
		}
		p.Refused(k, auth)
		time.Sleep(time.Second)
		if err := p.Check(Testing(ctx), k); err != nil {
			t.Fatal(err)
		}
		sent = time.Now()
		p.Wait(k, time.Hour, limit)
		p.Wait(k, time.Minute, limit)
		p.Accepted(k, sent)
		time.Sleep(59 * time.Minute)
		if err := p.Check(Testing(ctx), k); err != limit {
			t.Fatalf("test skipped active wait: %v", err)
		}
		time.Sleep(time.Minute)
		if err := p.Check(ctx, k); err != nil {
			t.Fatal(err)
		}
	})
}
