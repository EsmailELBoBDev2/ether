package debrid

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func TestProviderMediaRefusalStopsOtherEdgesAndProbesOnce(t *testing.T) {
	now := time.Now()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	e := &Engine{providerMedia: newProviderMediaBudget(), log: log, now: func() time.Time { return now }}
	route := mediaRoute{"test-service", "Test service"}
	ctx := context.WithValue(t.Context(), providerMediaKey{}, route)
	// The dialer has already seen both delivery edges.
	e.providerMedia.states[route.key] = &providerDialState{
		edges:   map[string]time.Time{"edge-a:443": now, "edge-b:443": now},
		refused: make(map[string]time.Time),
	}
	var calls atomic.Int32
	started := make(chan struct{})
	unblock := make(chan struct{})
	dial := e.wrapProviderDial(func(ctx context.Context, _, addr string) (net.Conn, error) {
		calls.Add(1)
		if addr == "recovery:443" {
			close(started)
			select {
			case <-unblock:
				local, peer := net.Pipe()
				peer.Close()
				return local, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return nil, syscall.ECONNREFUSED
	})
	if _, err := dial(ctx, "tcp", "edge-a:443"); !errors.Is(err, syscall.ECONNREFUSED) {
		t.Fatalf("first dial = %v", err)
	}
	if err := e.providerRefusal(route); err != nil {
		t.Fatalf("one edge marked the provider: %v", err)
	}
	if _, err := dial(ctx, "tcp", "edge-b:443"); !errors.Is(err, ErrProviderMediaRefused) {
		t.Fatalf("second edge did not mark the provider: %v", err)
	}
	if _, err := dial(ctx, "tcp", "edge-c:443"); !errors.Is(err, ErrProviderMediaRefused) || calls.Load() != 2 {
		t.Fatalf("paused provider dial = %v, physical dials = %d", err, calls.Load())
	}
	now = now.Add(providerFirstBackoff)
	probed := make(chan error, 1)
	go func() {
		conn, err := dial(ctx, "tcp", "recovery:443")
		if conn != nil {
			conn.Close()
		}
		probed <- err
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("recovery probe did not start")
	}
	if _, err := dial(ctx, "tcp", "edge-d:443"); !errors.Is(err, ErrProviderMediaRefused) || calls.Load() != 3 {
		t.Errorf("another dial ran during the probe: %v, physical dials = %d", err, calls.Load())
	}
	close(unblock)
	if err := <-probed; err != nil {
		t.Fatalf("recovery probe: %v", err)
	}
	if err := e.providerRefusal(route); err != nil {
		t.Fatalf("successful probe did not clear the provider: %v", err)
	}
}

func TestProviderPlaybackBypassesSaturatedPrefetch(t *testing.T) {
	e := &Engine{providerMedia: newProviderMediaBudget(), now: time.Now}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	ctx = context.WithValue(ctx, providerMediaKey{}, mediaRoute{"test-service", "Test service"})
	prefetch := context.WithValue(ctx, fetchModeKey{}, fetchPrefetch)
	for range providerConnections {
		release, err := e.admitProviderRequest(prefetch)
		if err != nil {
			t.Fatal(err)
		}
		defer release()
	}

	playback := context.WithValue(ctx, fetchModeKey{}, fetchReadAhead)
	release, err := e.admitProviderRequest(playback)
	if err != nil {
		t.Fatalf("playing read-ahead waited for a background slot: %v", err)
	}
	release()

	queued, stop := context.WithCancel(prefetch)
	stop()
	if _, err := e.admitProviderRequest(queued); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled prefetch: %v", err)
	}
}
