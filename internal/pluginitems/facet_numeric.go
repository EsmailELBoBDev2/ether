package pluginitems

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/braedonsaunders/ether/internal/libraryfilter"
	"github.com/braedonsaunders/ether/internal/store"
)

// numericFacetScope defines the rows shared by exact collection pages and
// display ranges. Callers supply the library, level and visibility predicate.
type numericFacetScope struct {
	column string
	from   string
	args   []any
}

func envelopeNumericFacet(column, predicate, itemWhere string, args []any) numericFacetScope {
	return numericFacetScope{column, " FROM plugin_items i WHERE " + itemWhere + " AND " + predicate, args}
}

func (s *Service) declaredNumericFacet(field, fieldType, itemWhere, fieldDrivenWhere string, itemArgs []any, smallLib bool) numericFacetScope {
	column, predicate, index := "f.v_int", "(f.v_text = '' OR f.v_int <> 0)", "plugin_item_fields_lookup_int"
	if fieldType == "float" {
		column, predicate, index = "f.v_real", "f.v_text = ''", "plugin_item_fields_lookup_real"
	}
	from := " FROM plugin_item_fields f"
	if !smallLib && store.DialectOf(s.db) == store.SQLite {
		// Keep grouping on the numeric lookup index rather than walking the
		// item index first and sorting its matching field rows.
		from += " INDEXED BY " + index + " CROSS"
		itemWhere = fieldDrivenWhere
	}
	return numericFacetScope{column,
		from + " JOIN plugin_items i ON i.item_ref = f.item_ref WHERE " + itemWhere + " AND f.field = ? AND " + predicate,
		append(slices.Clone(itemArgs), field)}
}

type facetNumber interface {
	int64 | float64
}

func numericFacetLabel[T facetNumber](value T) string {
	switch n := any(value).(type) {
	case int64:
		return strconv.FormatInt(n, 10)
	case float64:
		return strconv.FormatFloat(n, 'f', -1, 64)
	default:
		panic("unsupported facet number")
	}
}

func numericFacetPage[T facetNumber](ctx context.Context, db queryer, scope numericFacetScope, terms []string, byName bool, offset, limit int) ([]FacetBucket, T, error) {
	query := "SELECT " + scope.column + ", COUNT(*) AS cnt" + scope.from + " GROUP BY " + scope.column + " ORDER BY "
	if !byName {
		query += "cnt DESC, "
	}
	query += scope.column + " ASC"
	args := scope.args
	if len(terms) == 0 {
		query += " LIMIT ? OFFSET ?"
		args = append(slices.Clone(args), limit, offset)
		offset = 0
	}
	var first T
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, first, err
	}
	defer rows.Close()
	out := make([]FacetBucket, 0, limit)
	for rows.Next() {
		var value T
		var count int
		if err := rows.Scan(&value, &count); err != nil {
			return nil, first, err
		}
		label := numericFacetLabel(value)
		// Use the same decimal spelling for search and display on both engines.
		if !foldedWordsMatch(label, terms) {
			continue
		}
		if offset > 0 {
			offset--
			continue
		}
		if len(out) == 0 {
			first = value
		}
		out = append(out, FacetBucket{ID: label, Label: label, Count: count})
		if len(out) == limit {
			break
		}
	}
	return out, first, rows.Err()
}

type numericFacetRange struct {
	bucket    FacetBucket
	predicate string
	args      []any
}

func numericFacetSummary[T facetNumber](ctx context.Context, db *sql.DB, scope numericFacetScope, descending bool, makeRanges func(string, T, T) []numericFacetRange) ([]FacetBucket, error) {
	const exactLimit = 50
	opts := &sql.TxOptions{ReadOnly: true}
	if store.DialectOf(db) == store.Postgres {
		opts.Isolation = sql.LevelRepeatableRead
	}
	tx, err := db.BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	exact, minValue, err := numericFacetPage[T](ctx, tx, scope, nil, true, 0, exactLimit+1)
	if err != nil {
		return nil, err
	}
	if len(exact) <= exactLimit {
		if descending {
			slices.Reverse(exact)
		}
		return exact, nil
	}

	var maxValue T
	if err := tx.QueryRowContext(ctx, "SELECT MAX("+scope.column+")"+scope.from, scope.args...).Scan(&maxValue); err != nil {
		return nil, err
	}
	ranges := makeRanges(scope.column, minValue, maxValue)
	var query strings.Builder
	var args []any
	query.WriteString("SELECT CASE")
	for i, r := range ranges {
		fmt.Fprintf(&query, " WHEN %s THEN %d", r.predicate, i)
		args = append(args, r.args...)
	}
	query.WriteString(" END AS bucket_index, COUNT(*)" + scope.from + " GROUP BY bucket_index ORDER BY bucket_index")
	args = append(args, scope.args...)
	counts, err := tx.QueryContext(ctx, query.String(), args...)
	if err != nil {
		return nil, err
	}
	defer counts.Close()
	out := make([]FacetBucket, 0, len(ranges))
	for counts.Next() {
		var idx, count int
		if err := counts.Scan(&idx, &count); err != nil {
			return nil, err
		}
		bucket := ranges[idx].bucket
		bucket.Count = count
		out = append(out, bucket)
	}
	return out, counts.Err()
}

func intFacetRanges(column string, minValue, maxValue int64) []numericFacetRange {
	step := niceIntBucketStep(minValue, maxValue, 10)
	// Align to the step where representable, clipping the first and last
	// ranges at the limits of the integer domain.
	rem := minValue % step
	if rem < 0 {
		rem += step
	}
	lo := minValue
	width := step
	if minValue >= math.MinInt64+rem {
		lo -= rem
	} else {
		width -= rem
	}
	var ranges []numericFacetRange
	for {
		hi := int64(math.MaxInt64)
		if lo <= math.MaxInt64-(width-1) {
			hi = lo + (width - 1)
		}
		r := libraryfilter.IntRange{HasLo: true, Lo: lo, LoInc: true, HasHi: true, Hi: hi, HiInc: true}
		predicate, args := r.SQL(column)
		label := numericRangeLabel(numericFacetLabel(lo), numericFacetLabel(hi))
		if lo == hi {
			label = numericFacetLabel(lo)
		}
		ranges = append(ranges, numericFacetRange{FacetBucket{ID: fmt.Sprintf("%d..%d", lo, hi), Label: label}, predicate, args})
		if hi >= maxValue {
			return ranges
		}
		lo, width = hi+1, step
	}
}

func floatFacetRanges(column string, minValue, maxValue float64) []numericFacetRange {
	var ranges []numericFacetRange
	add := func(lo, hi float64, inclusive bool) {
		r := libraryfilter.FloatRange{HasLo: true, Lo: lo, LoInc: true, HasHi: true, Hi: hi, HiInc: inclusive}
		predicate, args := r.SQL(column)
		start, end := numericFacetLabel(lo), numericFacetLabel(hi)
		separator := "..<"
		if inclusive {
			separator = ".."
		}
		ranges = append(ranges, numericFacetRange{FacetBucket{ID: start + separator + end, Label: numericRangeLabel(start, end)}, predicate, args})
	}
	// Keep the usual rounded boundaries for ordinary scores. Interpolate
	// outside the exact integer range of float64 to avoid lossy or overflowing
	// integer conversions for unusually large custom values.
	const exactIntegerLimit = 1 << 52
	if minValue >= -exactIntegerLimit && maxValue <= exactIntegerLimit {
		step := float64(niceIntBucketStep(int64(math.Floor(minValue)), int64(math.Ceil(maxValue)), 10))
		for lo := math.Floor(minValue/step) * step; lo <= maxValue; lo += step {
			add(lo, lo+step, false)
		}
		return ranges
	}
	lo := minValue
	for i := 1; i < 10; i++ {
		p := float64(i) / 10
		hi := (1-p)*minValue + p*maxValue
		if hi > lo && hi < maxValue {
			add(lo, hi, false)
			lo = hi
		}
	}
	add(lo, maxValue, true)
	return ranges
}

func numericRangeLabel(lo, hi string) string {
	if strings.HasPrefix(lo, "-") {
		return lo + " to " + hi
	}
	return lo + "-" + hi
}
