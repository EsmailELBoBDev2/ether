package frontend

import (
	"context"
	"time"
)

// StopAfterRequest gives an already-authorized stop its own cleanup budget.
// A player can disconnect during startup or while sending its final report.
// Keep request values for dispatch to the node that owns the session.
func StopAfterRequest(parent context.Context, stop func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), 5*time.Second)
	defer cancel()
	return stop(ctx)
}
