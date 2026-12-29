package playback

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestPlaybackReservationCancelsAheadPreviewImmediately(t *testing.T) {
	h := newHarness(t, []*fakeRelease{mkv("A", 10000, time.Minute)}, []string{"A"})
	ctx, stop := h.m.WatchPreviewAhead(t.Context())
	defer stop()
	caps := defaultCaps("fixture")
	id := h.m.prepareIdentity(friend.ID, movieKey, caps, "", false, false)
	if err := h.m.reserve(t.Context(), friend, caps, id); err != nil {
		t.Fatal(err)
	}
	defer h.m.releaseReservation(t.Context(), id)
	if !errors.Is(ctx.Err(), context.Canceled) {
		t.Fatalf("ahead work is still live after playback admission: %v", ctx.Err())
	}

	during, stopDuring := h.m.WatchPreviewAhead(t.Context())
	defer stopDuring()
	if !errors.Is(during.Err(), context.Canceled) {
		t.Fatalf("ahead work starts during admission: %v", during.Err())
	}
}
