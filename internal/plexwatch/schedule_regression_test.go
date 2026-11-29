package plexwatch

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestDiscoverPassDeadlineRecordsBackoff(t *testing.T) {
	h := newHarness(t, 42)
	h.connect(t, 2, 42, 2)
	ctx := context.Background()
	acct, err := h.svc.requireMatch(ctx, 2, 42)
	if err != nil {
		t.Fatal(err)
	}
	status, err := h.svc.schedulePassWithTimeout(ctx, acct, 0)
	if !errors.Is(err, context.DeadlineExceeded) || status.Problem != "network" {
		t.Fatalf("deadline status = %+v, %v", status, err)
	}
	var lease, next, allowed int64
	var failures int
	err = h.db.QueryRow(`SELECT import_lease,import_failures,next_import,next_allowed FROM plexwatch_account WHERE user_id=2`).
		Scan(&lease, &failures, &next, &allowed)
	if err != nil || lease != 0 || failures != 1 || allowed != h.clock.Now().Add(time.Minute).UnixNano() || next < allowed {
		t.Fatalf("deadline persisted: lease=%d failures=%d next=%d allowed=%d err=%v", lease, failures, next, allowed, err)
	}
}

func TestStepAsideStatusIncludesMaximumCappedRetryJitter(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		delay time.Duration
		want  string
	}{{94 * time.Second, StepAsideStateMatching}, {112 * time.Second, StepAsideStateMatching}, {5 * time.Minute, StepAsideStateComplete}} {
		if got := stepAsideStateFrom(now.Unix(), now.Add(tc.delay).UnixNano(), 0, 0, "", now.UnixNano()); got != tc.want {
			t.Fatalf("delay %v = %s, want %s", tc.delay, got, tc.want)
		}
	}
}
