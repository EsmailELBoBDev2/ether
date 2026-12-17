package resolver

import (
	"context"
	"errors"
	"testing"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/newznab"
	"github.com/braedonsaunders/ether/internal/vault"
)

// A warm-up or check refused because the size cap evicted a good release is
// never counted against it: each place that reads a fetch error treats the
// refusal as a deferral, as it treats any work only Play may do. A plain
// "payload missing" (what the refusal would be without its own error) is a
// failure in each of them, which the second row shows.
func TestEvictedReleaseRefusalIsNeverAFailure(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name                         string
		err                          error
		deferred, permanent, reroute bool
	}{
		{"evicted, play only", newznab.ErrEvictedForPlay, true, false, false},
		{"plain payload missing", vault.ErrPayloadMissing, false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			attempt := describeSourceAttempt(ctx, validation{err: tc.err})
			if got := attempt.outcome == attemptDeferred; got != tc.deferred {
				t.Errorf("source attempt: outcome %v, reason %v; deferred = %v, want %v", attempt.outcome, attempt.reason, got, tc.deferred)
			}
			if got := permanentGrabFailure(tc.err); got != tc.permanent {
				t.Errorf("failed-grab mark = %v, want %v", got, tc.permanent)
			}
			// Usenet first: a failure falls back to the other sources.
			if got := (&usenetRouting{}).retry(ctx, tc.err); got != tc.reroute {
				t.Errorf("Usenet-first fallback = %v, want %v", got, tc.reroute)
			}
			// Owner pins, preferred pins and version slots keep the release
			// (not marked failed or unavailable) for foreground-only errors.
			if got := errors.Is(tc.err, core.ErrForegroundOnly); got != tc.deferred {
				t.Errorf("pin and version slot guard = %v, want %v", got, tc.deferred)
			}
		})
	}
}
