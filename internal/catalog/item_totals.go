package catalog

import (
	"context"
	"database/sql"
	"math"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

const itemTotalCap = core.ItemTotalMatchLimit - 1

// The extra match marks saturation. Keep capped counts out of the exact
// count caches: the same catalogue filters also serve exports and facets.
func countItemMatches(ctx context.Context, db *sql.DB, from string, args []any) (int, error) {
	var total int
	query := "SELECT COUNT(*) FROM (SELECT 1" + from + " LIMIT ?) matches"
	err := store.ScanRead(ctx, db, query, append(args[:len(args):len(args)], itemTotalCap+1), &total)
	return total, err
}

func (c *Catalog) itemPageTotal(ctx context.Context, kind core.MediaType, total, offset, limit, returned int) int {
	if returned <= limit {
		if returned == 0 {
			return min(total, offset)
		}
		return offset + returned
	}
	// The lookahead row proves another page exists after the returned window.
	total = max(total, min(offset, math.MaxInt-returned)+returned)
	if core.FirstPageItemTotal(ctx) && offset == 0 {
		// Infuse can stop at the first response's total. Use an upper bound
		// from the maintained kind counts when visibility prevents an exact
		// total. The frontend enables this only for the catalogue owner.
		where, args := "kind IN ('movie','show')", []any(nil)
		if kind != "" {
			where, args = "kind=?", []any{kind}
		}
		query := "SELECT COALESCE(SUM(n),0) FROM (" + statsSumSQL + ") tally WHERE " + where
		var upper int
		if err := store.ScanRead(ctx, c.metadataReader(ctx), query, args, &upper); err == nil {
			total = max(total, upper)
		}
	}
	return total
}
