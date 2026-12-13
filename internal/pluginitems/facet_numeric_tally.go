package pluginitems

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/libraryfilter"
	"github.com/braedonsaunders/ether/internal/store"
)

type facetNumberTally struct {
	lib                core.LibraryID
	level, kind, field string
}

func numericTally(lib core.LibraryID, level, field, fieldType, baseType string) facetNumberTally {
	t := facetNumberTally{lib: lib, level: level}
	if base, ok := libraryfilter.SplitDateDecadeFacet(field); ok && baseType == "date" {
		t.kind, t.field = "date-decade", base
		return t
	}
	switch field {
	case "year", "rating", "released":
		t.kind = field
		return t
	case "decade":
		if fieldType == "" {
			t.kind = "decade"
			return t
		}
	}
	switch fieldType {
	case "int", "float", "date", "duration":
		t.kind, t.field = fieldType, field
	}
	return t
}

const numericTallyScope = "library_id=? AND level=? AND kind=? AND field=?"

func (t facetNumberTally) args() []any {
	return []any{t.lib, t.level, t.kind, t.field}
}

func (t facetNumberTally) label(key int64) FacetBucket {
	id := strconv.FormatInt(key, 10)
	switch t.kind {
	case "float", "rating":
		id = numericFacetLabel(facetKeyFloat(key))
	case "decade", "date-decade":
		return FacetBucket{ID: id, Label: id + "s"}
	case "duration":
		b := libraryfilter.DurationBucketDefs[key]
		return FacetBucket{ID: b.ID, Label: b.Label}
	}
	return FacetBucket{ID: id, Label: id}
}

type facetNumberRow struct {
	key   int64
	count int
}

func (t facetNumberTally) page(ctx context.Context, db queryer, order string, terms []string, offset, limit int) ([]facetNumberRow, error) {
	query := "SELECT bucket,cnt FROM plugin_facet_number_count WHERE " + numericTallyScope +
		" AND shift=0 AND cnt>0 ORDER BY " + order
	args := t.args()
	if len(terms) == 0 {
		query += " LIMIT ? OFFSET ?"
		args = append(args, limit, offset)
		offset = 0
	}
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]facetNumberRow, 0, min(limit, 51))
	for rows.Next() {
		var row facetNumberRow
		if err := rows.Scan(&row.key, &row.count); err != nil {
			return nil, err
		}
		label := t.label(row.key)
		if !foldedWordsMatch(label.Label, terms) && !foldedWordsMatch(label.ID, terms) {
			continue
		}
		if offset > 0 {
			offset--
			continue
		}
		result = append(result, row)
		if len(result) == limit {
			break
		}
	}
	return result, rows.Err()
}

type facetNumberBlock struct {
	shift int
	key   int64
}

// facetNumberBlocks splits an inclusive key range into aligned radix-16
// subranges. A split uses at most 16 levels regardless of library size.
func facetNumberBlocks(lo, hi int64) []facetNumberBlock {
	if hi < lo {
		return nil
	}
	const sign = uint64(1) << 63
	start, end := uint64(lo)^sign, uint64(hi)^sign
	var blocks []facetNumberBlock
	for {
		shift := 0
		for shift < 60 {
			next := shift + 4
			mask := (uint64(1) << next) - 1
			if start&mask != 0 || start|mask > end {
				break
			}
			shift = next
		}
		blocks = append(blocks, facetNumberBlock{shift, int64(start^sign) >> shift})
		last := start | ((uint64(1) << shift) - 1)
		if last == end {
			return blocks
		}
		start = last + 1
	}
}

type tallyFacetBucket struct {
	FacetBucket
	blocks []facetNumberBlock
}

func (t facetNumberTally) value(row facetNumberRow) tallyFacetBucket {
	b := t.label(row.key)
	b.Count = row.count
	return tallyFacetBucket{b, []facetNumberBlock{{key: row.key}}}
}

func readFacetSnapshot(ctx context.Context, db *sql.DB) (*sql.Tx, error) {
	opts := &sql.TxOptions{ReadOnly: true}
	if store.DialectOf(db) == store.Postgres {
		opts.Isolation = sql.LevelRepeatableRead
	}
	return db.BeginTx(ctx, opts)
}

func (t facetNumberTally) summary(ctx context.Context, db queryer) ([]tallyFacetBucket, error) {
	exactLimit, order := 51, "bucket ASC"
	switch t.kind {
	case "duration":
		exactLimit = len(libraryfilter.DurationBucketDefs)
	case "date", "released":
		exactLimit, order = 9000, "bucket DESC"
	case "decade", "date-decade":
		exactLimit, order = 900, "bucket DESC"
	}
	rows, err := t.page(ctx, db, order, nil, 0, exactLimit)
	if err != nil {
		return nil, err
	}
	if exactLimit != 51 || len(rows) < exactLimit {
		out := make([]tallyFacetBucket, 0, len(rows))
		for _, row := range rows {
			out = append(out, t.value(row))
		}
		if t.kind == "year" {
			slices.Reverse(out)
		}
		return out, nil
	}

	maximum, err := t.page(ctx, db, "bucket DESC", nil, 0, 1)
	if err != nil || len(maximum) == 0 {
		return nil, err
	}
	minKey, maxKey := rows[0].key, maximum[0].key
	floating := t.kind == "rating" || t.kind == "float"
	var ranges []numericFacetRange
	if floating {
		ranges = floatFacetRanges("bucket", facetKeyFloat(minKey), facetKeyFloat(maxKey))
	} else {
		ranges = intFacetRanges("bucket", minKey, maxKey)
	}
	buckets := make([]tallyFacetBucket, len(ranges))
	for i, r := range ranges {
		var lo, hi int64
		if floating {
			parsed, _ := libraryfilter.ParseFloatRange(r.bucket.ID)
			lo = facetFloatKey(parsed.Lo)
			highValue := parsed.Hi
			if !parsed.HiInc {
				highValue = math.Nextafter(highValue, math.Inf(-1))
			}
			hi = facetFloatKey(highValue)
		} else {
			parsed, _ := libraryfilter.ParseIntRange(r.bucket.ID)
			lo, hi = parsed.Lo, parsed.Hi
		}
		buckets[i] = tallyFacetBucket{r.bucket, facetNumberBlocks(max(lo, minKey), min(hi, maxKey))}
	}
	if err := t.rangeCounts(ctx, db, buckets); err != nil {
		return nil, err
	}
	return slices.DeleteFunc(buckets, func(b tallyFacetBucket) bool { return b.Count == 0 }), nil
}

func (t facetNumberTally) rangeCounts(ctx context.Context, db queryer, buckets []tallyFacetBucket) error {
	// Batch point lookups, keeping the bind count below SQLite's limit.
	const batchSize = 250
	var tuples []string
	var args []any
	flush := func() error {
		if len(tuples) == 0 {
			return nil
		}
		query := "WITH wanted(idx,shift,bucket) AS (VALUES " + strings.Join(tuples, ",") + `)
SELECT w.idx,SUM(c.cnt) FROM wanted w CROSS JOIN plugin_facet_number_count c
WHERE ` + numericTallyScope + ` AND c.shift=w.shift AND c.bucket=w.bucket GROUP BY w.idx`
		rows, err := db.QueryContext(ctx, query, append(args, t.args()...)...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var idx, count int
			if err := rows.Scan(&idx, &count); err != nil {
				return err
			}
			buckets[idx].Count += count
		}
		tuples, args = tuples[:0], args[:0]
		return rows.Err()
	}
	for idx, b := range buckets {
		for _, block := range b.blocks {
			tuples = append(tuples, "(CAST(? AS INTEGER), CAST(? AS INTEGER), CAST(? AS BIGINT))")
			args = append(args, idx, block.shift, block.key)
			if len(tuples) == batchSize {
				if err := flush(); err != nil {
					return err
				}
			}
		}
	}
	return flush()
}

func (t facetNumberTally) newest(ctx context.Context, db queryer, bucket tallyFacetBucket) (string, error) {
	if len(bucket.blocks) == 0 {
		return "", nil
	}
	if len(bucket.blocks) == 1 {
		var ref string
		block := bucket.blocks[0]
		err := db.QueryRowContext(ctx, `SELECT item_ref FROM plugin_facet_number_member WHERE `+
			numericTallyScope+` AND shift=? AND bucket=? ORDER BY released DESC,added_at DESC,year DESC,item_ref LIMIT 1`,
			append(t.args(), block.shift, block.key)...).Scan(&ref)
		return ref, err
	}
	var arms []string
	var args []any
	for i, block := range bucket.blocks {
		arms = append(arms, fmt.Sprintf(`SELECT * FROM (
SELECT item_ref,released,added_at,year FROM plugin_facet_number_member WHERE %s
AND shift=? AND bucket=? ORDER BY released DESC,added_at DESC,year DESC,item_ref LIMIT 1) b%d`, numericTallyScope, i))
		args = append(args, t.args()...)
		args = append(args, block.shift, block.key)
	}
	var ref string
	err := db.QueryRowContext(ctx, "SELECT item_ref FROM ("+strings.Join(arms, " UNION ALL ")+
		") b ORDER BY released DESC,added_at DESC,year DESC,item_ref LIMIT 1", args...).Scan(&ref)
	return ref, err
}

func (s *Service) numericTallyBuckets(ctx context.Context, tally facetNumberTally) ([]FacetBucket, error) {
	tx, err := readFacetSnapshot(ctx, s.db)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	buckets, err := tally.summary(ctx, tx)
	if err != nil {
		return nil, err
	}
	result := make([]FacetBucket, 0, len(buckets))
	for _, b := range buckets {
		result = append(result, b.FacetBucket)
	}
	return result, nil
}

func (s *Service) numericTallyCollections(ctx context.Context, tally facetNumberTally, byName bool, terms []string, offset, limit int) (FacetCollectionsPage, error) {
	tx, err := readFacetSnapshot(ctx, s.db)
	if err != nil {
		return FacetCollectionsPage{}, err
	}
	defer tx.Rollback()
	var buckets []tallyFacetBucket
	switch tally.kind {
	case "year", "rating", "duration":
		buckets, err = tally.summary(ctx, tx)
		if err != nil {
			return FacetCollectionsPage{}, err
		}
		buckets = slices.DeleteFunc(buckets, func(b tallyFacetBucket) bool {
			return !foldedWordsMatch(b.Label, terms) && !foldedWordsMatch(b.ID, terms)
		})
		slices.SortStableFunc(buckets, func(a, b tallyFacetBucket) int {
			if !byName && a.Count != b.Count {
				if a.Count > b.Count {
					return -1
				}
				return 1
			}
			if facetNameLess(a.Label, b.Label) {
				return -1
			}
			if facetNameLess(b.Label, a.Label) {
				return 1
			}
			return 0
		})
		start := min(offset, len(buckets))
		buckets = buckets[start : start+min(limit+1, len(buckets)-start)]
	default:
		order := "bucket ASC"
		if !byName {
			order = "cnt DESC, bucket ASC"
		}
		rows, err := tally.page(ctx, tx, order, terms, offset, limit+1)
		if err != nil {
			return FacetCollectionsPage{}, err
		}
		for _, row := range rows {
			buckets = append(buckets, tally.value(row))
		}
	}
	more := len(buckets) > limit
	buckets = buckets[:min(len(buckets), limit)]
	refs := make([]string, len(buckets))
	for i, bucket := range buckets {
		ref, err := tally.newest(ctx, tx, bucket)
		if err != nil {
			return FacetCollectionsPage{}, err
		}
		refs[i] = ref
	}
	if err := tx.Commit(); err != nil {
		return FacetCollectionsPage{}, err
	}
	items, err := s.resolveItemsByRefs(ctx, refs, true)
	if err != nil {
		return FacetCollectionsPage{}, err
	}
	out := FacetCollectionsPage{Items: make([]FacetCollection, len(buckets)), More: more}
	for i, b := range buckets {
		out.Items[i] = FacetCollection{ID: b.ID, Label: b.Label, Count: b.Count}
		if item, ok := items[refs[i]]; ok {
			out.Items[i].NewestItem = &item
		}
	}
	return out, nil
}
