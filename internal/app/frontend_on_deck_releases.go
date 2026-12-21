package app

import (
	"context"
	"slices"

	"github.com/braedonsaunders/ether/internal/core"
)

func (s surfaceEditions) WithOnDeckReleasePage(ctx context.Context, titles []core.Title) context.Context {
	if s.app == nil || s.app.resolver == nil {
		return ctx
	}
	titles = slices.DeleteFunc(slices.Clone(titles), func(title core.Title) bool {
		return s.app.isKindPlaybackKey(title.Key)
	})
	return s.app.resolver.WithOnDeckReleasePage(ctx, titles)
}
