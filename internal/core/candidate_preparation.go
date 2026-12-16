package core

import "context"

type candidatePreparationKey struct{}

// WithCandidateTitlePreparation installs a request-local batch for the
// surface policy applied to candidate pools before ranking.
func WithCandidateTitlePreparation(ctx context.Context, prepare func(context.Context, *User, []Title) context.Context) context.Context {
	return context.WithValue(ctx, candidatePreparationKey{}, prepare)
}

func PrepareCandidateTitles(ctx context.Context, user *User, titles []Title) context.Context {
	if prepare, ok := ctx.Value(candidatePreparationKey{}).(func(context.Context, *User, []Title) context.Context); ok && prepare != nil {
		return prepare(ctx, user, titles)
	}
	return ctx
}
