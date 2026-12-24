package core

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

// A start waits for a disk that wakes up, but not for a mount that hangs. What
// arrives too late is still cleaned up.
func TestLocalStartupWaitHasALimit(t *testing.T) {
	for name, tc := range map[string]struct {
		takes time.Duration
		ok    bool
	}{
		"a disk that wakes up": {13 * time.Second, true},
		"a mount that hangs":   {65 * time.Second, false},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx := WithLocalStartupWait(WithExplicitPlay(t.Context()))
				cleaned := 0
				start := time.Now()
				value, err := RunLocalStartupIO(ctx, func() error { return nil }, func(int) { cleaned++ }, func() (int, error) {
					time.Sleep(tc.takes)
					return 7, nil
				})
				if took := time.Since(start); took != min(tc.takes, LocalStartupLimit) {
					t.Errorf("answered after %v", took)
				}
				if tc.ok != (err == nil && value == 7) || !tc.ok && (!errors.Is(err, ErrSourceUnavailable) || errors.Is(err, context.DeadlineExceeded)) {
					t.Errorf("%d, %v", value, err)
				}
				time.Sleep(2 * time.Minute)
				if tc.ok != (cleaned == 0) {
					t.Errorf("cleaned up %d times", cleaned)
				}
			})
		})
	}
}
