package localmedia

import "context"

// PollAll is one turn of the server's own checks.
func (r *Runner) PollAll(ctx context.Context) { r.pollOnceAll(ctx) }
