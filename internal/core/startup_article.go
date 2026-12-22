package core

import "context"

type startupArticleKey struct{}

// WithStartupArticle marks a context whose article reads open a copy before
// play starts (the layout probe and the first read of a source). The Usenet
// fetcher can race unmetered providers with spare capacity after a refusal.
// Reads that are not needed to start a copy (read-ahead, cache fill,
// downloads, mid-play reads) must not carry it.
func WithStartupArticle(ctx context.Context) context.Context {
	return context.WithValue(ctx, startupArticleKey{}, true)
}

// IsStartupArticle reports whether ctx was marked with WithStartupArticle.
func IsStartupArticle(ctx context.Context) bool {
	return ctx.Value(startupArticleKey{}) == true
}
