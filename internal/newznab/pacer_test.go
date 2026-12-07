package newznab

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

func TestHostPacerLearnsAndRelaxes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		hosts := NewHostLimiter(0)
		p := hosts.pacer("https://example.com:443")
		if err := p.wait(t.Context(), paceForeground, 0); err != nil || p.interval != 0 {
			t.Fatalf("first request should go unpaced: %v", err)
		}
		p.noteThrottle()
		if shared := hosts.pacer("https://example.com:443"); shared != p || shared.interval <= 0 {
			t.Fatal("throttle did not teach the host a pacing rate")
		}
		if other := hosts.pacer("https://example.org:443"); other.interval != 0 {
			t.Fatal("throttle paced another origin")
		}
		learned := p.interval
		time.Sleep(paceQuietPeriod)
		if relaxed := p.shortInterval(time.Now()); relaxed <= 0 || relaxed >= learned {
			t.Fatal("pacer did not gradually relax after a quiet period")
		}
		time.Sleep(24 * time.Hour)
		if p.shortInterval(time.Now()) != 0 {
			t.Fatal("pacer did not return to unpaced")
		}
	})
}

func TestPacerCancelledContextReturnsImmediately(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var p pacer
		p.noteHeader(time.Minute, paceQuietPeriod)
		if err := p.wait(t.Context(), paceForeground, 0); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if err := p.wait(ctx, paceForeground, 0); !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v", err)
		}
		ctx, cancel = context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if _, ok := PacedRetryAfter(p.wait(ctx, paceForeground, 0)); !ok {
			t.Fatal("foreground turn beyond the deadline was not refused")
		}
	})
}

func TestCacheHitsBypassPacing(t *testing.T) {
	f := newFakeIndexer(t, "")
	c := New(testConfig(f.server.URL), nil, Options{})
	req := core.SearchRequest{Type: core.TypeMovie, IDs: core.IDs{IMDB: "tt0133093"}, Title: "The Signal", Year: 1999}
	if _, err := c.Search(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	c.hosts.pacer(hostKey(f.server.URL)).noteHeader(time.Minute, paceQuietPeriod)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if _, err := c.Search(ctx, req); err != nil {
		t.Fatalf("cached search: %v", err)
	}
}
