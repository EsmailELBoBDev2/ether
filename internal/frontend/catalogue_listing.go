package frontend

import "context"

type catalogueListingReleaseKey struct{}

// WithCatalogueListingRelease attaches the idempotent release for a listing permit.
func WithCatalogueListingRelease(ctx context.Context, release func()) context.Context {
	return context.WithValue(ctx, catalogueListingReleaseKey{}, release)
}

// FinishCatalogueListing releases the listing permit before decorating or encoding the page.
func FinishCatalogueListing(ctx context.Context) {
	if release, ok := ctx.Value(catalogueListingReleaseKey{}).(func()); ok {
		release()
	}
}
