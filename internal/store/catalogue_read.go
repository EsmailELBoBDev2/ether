package store

import "context"

type bulkCatalogueReadKey struct{}

// WithBulkCatalogueRead selects the read pool for broad interactive listings.
func WithBulkCatalogueRead(ctx context.Context) context.Context {
	return context.WithValue(ctx, bulkCatalogueReadKey{}, true)
}

func BulkCatalogueRead(ctx context.Context) bool {
	bulk, _ := ctx.Value(bulkCatalogueReadKey{}).(bool)
	return bulk
}
