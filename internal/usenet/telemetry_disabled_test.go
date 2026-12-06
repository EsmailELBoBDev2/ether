package usenet

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/telemetry"
)

// With telemetry off, a body fetch's span hooks must reduce to one Enabled
// check: no span, no attributes, no allocation.

func TestTelemetryOffBodySpanDoesNotAllocate(t *testing.T) {
	defer telemetry.SetEnabledForTest(false)()
	ctx := context.Background()
	errFetch := errors.New("fetch failed")
	if n := testing.AllocsPerRun(1000, func() {
		spanCtx, span := beginBodySpan(ctx, nil, core.PriorityLive)
		if span != nil || spanCtx != ctx {
			t.Fatal("telemetry off opened a body span")
		}
		span.end(nil, core.PriorityLive, nil, 0, 0, time.Millisecond, nil, errFetch)
	}); n != 0 {
		t.Fatalf("telemetry-off body span hooks allocate %.1f times per fetch", n)
	}
}

func BenchmarkTelemetryOffBodySpan(b *testing.B) {
	defer telemetry.SetEnabledForTest(false)()
	ctx := context.Background()
	b.ReportAllocs()
	for b.Loop() {
		_, span := beginBodySpan(ctx, nil, core.PriorityLive)
		span.end(nil, core.PriorityLive, nil, 0, 0, time.Millisecond, nil, nil)
	}
}
