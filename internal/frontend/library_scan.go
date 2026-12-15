package frontend

import (
	"context"

	"github.com/braedonsaunders/ether/internal/core"
)

// LibraryScanner exposes real paths for administrator requests and admits
// scans to the host's background worker. Item keys and view IDs have already
// been checked against the caller's library access.
type LibraryScanner interface {
	Locations(context.Context) (map[core.LibraryID][]string, error)
	ItemPaths(context.Context, []RatingKey) (map[RatingKey]string, error)
	QueueScan(full bool, paths []string) bool
}
