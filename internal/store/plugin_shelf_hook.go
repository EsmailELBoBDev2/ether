package store

import (
	"context"
	"database/sql"

	"github.com/braedonsaunders/ether/internal/core"
)

var pluginShelfWrite func(context.Context, *sql.Tx, Dialect, []core.RatingKey) error

func RegisterPluginShelfWrite(fn func(context.Context, *sql.Tx, Dialect, []core.RatingKey) error) {
	pluginShelfWrite = fn
}

// MaintainPluginShelves refreshes projections of the changed title keys in
// the same transaction as their owner annotations or collection membership.
func MaintainPluginShelves(ctx context.Context, tx *sql.Tx, d Dialect, keys ...core.RatingKey) error {
	if pluginShelfWrite == nil {
		return nil
	}
	return pluginShelfWrite(ctx, tx, d, keys)
}

var pluginCollectionImport func(context.Context, *sql.Tx, Dialect, int64, []core.RatingKey) error

func RegisterPluginCollectionImport(fn func(context.Context, *sql.Tx, Dialect, int64, []core.RatingKey) error) {
	pluginCollectionImport = fn
}

// StageImportedPluginCollection updates the provider's stored collection
// entries before the import transaction publishes its membership.
func StageImportedPluginCollection(ctx context.Context, tx *sql.Tx, d Dialect, id int64, keys []core.RatingKey) error {
	if pluginCollectionImport == nil {
		return nil
	}
	return pluginCollectionImport(ctx, tx, d, id, keys)
}
