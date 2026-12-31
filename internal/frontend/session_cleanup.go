package frontend

import (
	"context"
	"errors"
	"time"
)

// StopAfterRequest lets an authorized stop finish while the player waits.
// After a disconnect, allow five more seconds to save the last position
// and release the session on its owning node.
func StopAfterRequest(parent context.Context, stop func(context.Context) error) error {
	ctx, cancel := context.WithCancelCause(context.WithoutCancel(parent))
	defer cancel(nil)
	detach := context.AfterFunc(parent, func() {
		select {
		case <-ctx.Done():
		case <-time.After(5 * time.Second):
			cancel(context.DeadlineExceeded)
		}
	})
	defer detach()
	return stop(ctx)
}

// ErrPlayMoved answers a quiet app's Stop when another server of the cluster
// has the play now. The caller only forgets what it kept about it.
var ErrPlayMoved = errors.New("another server plays this now")

type appQuiet struct{}

// AppQuiet marks a Stop that this server decides on because the app went quiet
// here. It is not the viewer's Stop: an app that moved to another server is
// quiet here too, and its film goes on there.
func AppQuiet(ctx context.Context) context.Context {
	return context.WithValue(ctx, appQuiet{}, true)
}

// IsAppQuiet reports a Stop marked by AppQuiet.
func IsAppQuiet(ctx context.Context) bool { return ctx.Value(appQuiet{}) != nil }
