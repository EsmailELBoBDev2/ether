package store

import "context"

type catalogueReadAdmissionKey struct{}

// WithCatalogueReadAdmission attaches request-scoped admission for uncached
// catalogue reads. Other database work, such as authentication, is independent.
func WithCatalogueReadAdmission(ctx context.Context, acquire func(context.Context) (func(), error)) context.Context {
	return context.WithValue(ctx, catalogueReadAdmissionKey{}, acquire)
}

// beginCatalogueRead takes a slot for one uncached statement.
func beginCatalogueRead(ctx context.Context) (func(), error) {
	if acquire, ok := ctx.Value(catalogueReadAdmissionKey{}).(func(context.Context) (func(), error)); ok {
		return acquire(ctx)
	}
	return nil, nil
}
