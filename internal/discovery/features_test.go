package discovery

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

func waitForLocalized(t *testing.T, d *Features, title *core.Title) *core.Title {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if out := d.CachedLocalized(title, "fr"); out != nil {
			return out
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("title %d was never localized", title.Key)
	return nil
}

func TestLocalizedArtworkSurvivesALargeHome(t *testing.T) {
	d := &Features{Localize: func(_ context.Context, in *core.Title, _ string) (*core.Title, error) {
		out := *in
		out.LogoPath = "/fr" + in.LogoPath
		return &out, nil
	}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go d.Run(ctx)
	titles := make([]core.Title, 1500)
	for n := range titles {
		titles[n] = core.Title{Key: core.MovieKey(int64(n + 1)), Type: core.TypeMovie, LogoPath: "/en.png"}
		d.CachedLocalized(&titles[n], "fr")
	}
	for n := range titles {
		waitForLocalized(t, d, &titles[n])
	}
	for n := range titles {
		if out := d.CachedLocalized(&titles[n], "fr"); out == nil || out.LogoPath != "/fr/en.png" {
			t.Fatalf("title %d lost its localized logo: %+v", n, out)
		}
	}
}

func TestLocalizedArtworkOutlivesAFailedRefresh(t *testing.T) {
	var calls atomic.Int32
	d := &Features{Localize: func(_ context.Context, in *core.Title, _ string) (*core.Title, error) {
		out := *in
		if calls.Add(1) > 1 {
			return &out, errors.New("provider unavailable")
		}
		out.LogoPath = "/fr.png"
		return &out, nil
	}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go d.Run(ctx)
	title := core.Title{Key: core.MovieKey(1), Type: core.TypeMovie, LogoPath: "/en.png"}
	waitForLocalized(t, d, &title)
	d.mu.Lock()
	for key, entry := range d.cache {
		entry.at = time.Now().Add(-7 * time.Hour)
		d.cache[key] = entry
	}
	d.mu.Unlock()
	d.CachedLocalized(&title, "fr")
	for deadline := time.Now().Add(5 * time.Second); calls.Load() < 2 && time.Now().Before(deadline); {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond)
	if out := d.CachedLocalized(&title, "fr"); out == nil || out.LogoPath != "/fr.png" {
		t.Fatalf("a failed refresh dropped the localized logo: %+v", out)
	}
}
