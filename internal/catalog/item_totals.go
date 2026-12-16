package catalog

import (
	"context"
	"database/sql"
	"math"

	"github.com/braedonsaunders/ether/internal/store"
)

const itemTotalCap = 1024

// The extra match marks saturation. Keep capped counts out of the exact
// count caches: the same catalogue filters also serve exports and facets.
func countItemMatches(ctx context.Context, db *sql.DB, from string, args []any) (int, error) {
	var total int
	query := "SELECT COUNT(*) FROM (SELECT 1" + from + " LIMIT ?) matches"
	err := store.ScanRead(ctx, db, query, append(args[:len(args):len(args)], itemTotalCap+1), &total)
	return total, err
}

func itemPageTotal(total, offset, limit, returned int) int {
	if returned < limit {
		if returned == 0 {
			return min(total, offset)
		}
		return offset + returned
	}
	// A full page can continue past the count cap. The following request
	// can still open its ordinal even when it exceeds that cap.
	return max(total, min(offset, math.MaxInt-returned-1)+returned+1)
}
