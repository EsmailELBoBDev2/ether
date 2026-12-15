package store

import "context"

type catalogueReadAdmissionKey struct{}

// WithCatalogueReadAdmission attaches request-scoped admission for uncached
// catalogue reads. Other database work, such as authentication, is independent.
func WithCatalogueReadAdmission(ctx context.Context, acquire func(context.Context) error) context.Context {
	return context.WithValue(ctx, catalogueReadAdmissionKey{}, acquire)
}

// AdmitCatalogueRead runs before checking out a connection, after cache lookup.
func AdmitCatalogueRead(ctx context.Context) error {
	if acquire, ok := ctx.Value(catalogueReadAdmissionKey{}).(func(context.Context) error); ok {
		return acquire(ctx)
	}
	return nil
}
