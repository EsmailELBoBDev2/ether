package frontend

import "context"

type cataloguePageAssemblyKey struct{}

// WithCataloguePageAssembly sets the transition from listing to page
// assembly. begin may be called more than once on the same request.
func WithCataloguePageAssembly(ctx context.Context, begin func() error) context.Context {
	return context.WithValue(ctx, cataloguePageAssemblyKey{}, begin)
}

// BeginCataloguePageAssembly finishes listing before decorating or encoding.
func BeginCataloguePageAssembly(ctx context.Context) error {
	if begin, ok := ctx.Value(cataloguePageAssemblyKey{}).(func() error); ok {
		return begin()
	}
	return nil
}
