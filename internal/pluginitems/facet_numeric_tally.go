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

// seekRank descends a radix index by subtree size and returns the last
// prefix and the ordinal inside it. Each of the 16 steps reads at most 16
// adjacent rows. The leaf page then starts with an indexed key predicate.
func (t facetNumberTally) seekRank(ctx context.Context, db queryer, searchKey string, sortCount int64, offset, minShift int) (prefix int64, remaining int, found bool, err error) {
	var lo, hi int64 = -8, 7
	for shift := 60; shift >= minShift; shift -= 4 {
		order := "ASC"
		if sortCount == 0 {
			order = "DESC"
		}
		query := "SELECT bucket,n FROM plugin_facet_number_rank WHERE " + numericTallyScope +
			" AND search_key=? AND sort_count=? AND shift=? AND bucket BETWEEN ? AND ? ORDER BY bucket " + order
		rows, err := db.QueryContext(ctx, query, append(t.args(), searchKey, sortCount, shift, lo, hi)...)
		if err != nil {
			return 0, 0, false, err
		}
		found = false
		for rows.Next() {
			var n int
			if err := rows.Scan(&prefix, &n); err != nil {
				rows.Close()
				return 0, 0, false, err
			}
			if offset < n {
				found = true
				break
			}
			offset -= n
		}
		err = rows.Err()
		rows.Close()
		if err != nil || !found {
			return 0, 0, false, err
		}
		if shift > minShift {
			lo, hi = prefix*16, prefix*16+15
		}
	}
	return prefix, offset, true, nil
}

// Numeric labels have one or two digit words. A longer prefix implies any
// shorter prefix of the same word, so retain only independent prefixes.
func numericFacetSearchKey(terms []string) (string, bool) {
	prefixes := make([]string, 0, len(terms))
	for _, term := range terms {
		if strings.Trim(term, "0123456789") != "" {
			return "", false
		}
		implied := false
		for _, other := range terms {
			if len(other) > len(term) && strings.HasPrefix(other, term) {
				implied = true
				break
			}
		}
		if !implied {
			prefixes = append(prefixes, term)
		}
	}
	if len(prefixes) > 2 {
		return "", false
	}
	slices.Sort(prefixes)
	return strings.Join(prefixes, ":"), true
}

func (t facetNumberTally) page(ctx context.Context, db queryer, order string, terms []string, offset, limit int) ([]facetNumberRow, error) {
	query := "SELECT bucket,cnt FROM plugin_facet_number_count WHERE " + numericTallyScope +
		" AND shift=0 AND cnt>0"
	exactPage := t.kind == "int" || t.kind == "float"
	searchKey := ""
	args := t.args()
	if len(terms) > 0 && exactPage {
		var ok bool
		searchKey, ok = numericFacetSearchKey(terms)
		if !ok {
			return nil, nil
		}
		query = "SELECT bucket,cnt FROM plugin_facet_number_search WHERE " + numericTallyScope + " AND search_key=?"
		args = append(args, searchKey)
		terms = nil
	}

	if len(terms) == 0 && offset > 0 && exactPage {
		sortCount := int64(-1)
		if order == "cnt DESC, bucket ASC" {
			var ok bool
			var err error
			sortCount, offset, ok, err = t.seekRank(ctx, db, searchKey, 0, offset, 0)
			if err != nil || !ok {
				return nil, err
			}
		}
		prefix, remainder, ok, err := t.seekRank(ctx, db, searchKey, sortCount, offset, 4)
		if err != nil || !ok {
			return nil, err
		}
		if sortCount > 0 {
			first, err := t.fetchPage(ctx, db, query+" AND cnt=? AND bucket>=? ORDER BY bucket LIMIT ? OFFSET ?",
				append(slices.Clone(args), sortCount, prefix*16, limit, remainder), nil, 0, limit)
			if err != nil || len(first) == limit {
				return first, err
			}
			rest, err := t.fetchPage(ctx, db, query+" AND cnt<? ORDER BY "+order+" LIMIT ?",
				append(args, sortCount, limit-len(first)), nil, 0, limit-len(first))
			return append(first, rest...), err
		}
		query += " AND bucket>=?"
		args = append(args, prefix*16)
		offset = remainder
	}
	query += " ORDER BY " + order
	if len(terms) == 0 {
		query += " LIMIT ? OFFSET ?"
		args = append(args, limit, offset)
		offset = 0
	}
	return t.fetchPage(ctx, db, query, args, terms, offset, limit)
}

func (t facetNumberTally) fetchPage(ctx context.Context, db queryer, query string, args []any, terms []string, offset, limit int) ([]facetNumberRow, error) {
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
	lo, hi int64
	ref    string
}

func (t facetNumberTally) value(row facetNumberRow) tallyFacetBucket {
	b := t.label(row.key)
	b.Count = row.count
	return tallyFacetBucket{FacetBucket: b, blocks: []facetNumberBlock{{key: row.key}}, lo: row.key, hi: row.key}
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
	buckets := t.ranges(rows[0].key, maximum[0].key)
	if err := t.rangeCounts(ctx, db, buckets); err != nil {
		return nil, err
	}
	return slices.DeleteFunc(buckets, func(b tallyFacetBucket) bool { return b.Count == 0 }), nil
}

func (t facetNumberTally) ranges(minKey, maxKey int64) []tallyFacetBucket {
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
		lo, hi = max(lo, minKey), min(hi, maxKey)
		buckets[i] = tallyFacetBucket{FacetBucket: r.bucket, blocks: facetNumberBlocks(lo, hi), lo: lo, hi: hi}
	}
	return buckets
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
SELECT w.idx,COALESCE(SUM((
	SELECT c.cnt FROM plugin_facet_number_count c
	WHERE ` + numericTallyScope + ` AND c.shift=w.shift AND c.bucket=w.bucket
	LIMIT 1
)),0) FROM wanted w GROUP BY w.idx`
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

func (s *Service) numericTallyBuckets(ctx context.Context, tally facetNumberTally, policy *libraryfilter.Filter) ([]FacetBucket, error) {
	visibility, visArgs, err := s.numericFacetVisibility(ctx, tally.lib, policy)
	if err != nil {
		return nil, err
	}
	tx, err := readFacetSnapshot(ctx, s.db)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var buckets []tallyFacetBucket
	if policy.Passive() {
		buckets, err = tally.summary(ctx, tx)
	} else {
		buckets, _, err = numericViewerBuckets(ctx, tx, store.DialectOf(s.db), tally, visibility, visArgs, true)
	}
	if err != nil {
		return nil, err
	}
	result := make([]FacetBucket, 0, len(buckets))
	for _, b := range buckets {
		result = append(result, b.FacetBucket)
	}
	return result, nil
}

func (s *Service) numericTallyCollections(ctx context.Context, tally facetNumberTally, policy *libraryfilter.Filter, byName bool, terms []string, offset, limit int) (FacetCollectionsPage, error) {
	visibility, visArgs, err := s.numericFacetVisibility(ctx, tally.lib, policy)
	if err != nil {
		return FacetCollectionsPage{}, err
	}
	tx, err := readFacetSnapshot(ctx, s.db)
	if err != nil {
		return FacetCollectionsPage{}, err
	}
	defer tx.Rollback()
	var buckets []tallyFacetBucket
	incomplete := false
	switch {
	case !policy.Passive(), tally.kind == "year", tally.kind == "rating", tally.kind == "duration":
		exactPage := tally.kind == "int" || tally.kind == "float"
		if policy.Passive() {
			buckets, err = tally.summary(ctx, tx)
		} else {
			buckets, incomplete, err = numericViewerBuckets(ctx, tx, store.DialectOf(s.db), tally, visibility, visArgs, !exactPage)
		}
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
			if exactPage {
				if a.lo < b.lo {
					return -1
				}
				if a.lo > b.lo {
					return 1
				}
				return 0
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
	refs := make([]core.ItemRef, len(buckets))
	for i, bucket := range buckets {
		ref := bucket.ref
		if ref == "" {
			ref, err = tally.newest(ctx, tx, bucket)
			if err != nil {
				return FacetCollectionsPage{}, err
			}
		}
		refs[i] = core.ItemRef(ref)
	}
	items, err := queryItemsByRef(ctx, tx, refs)
	if err != nil {
		return FacetCollectionsPage{}, err
	}
	if err := tx.Commit(); err != nil {
		return FacetCollectionsPage{}, err
	}
	byRef := make(map[core.ItemRef]core.KindItem, len(items))
	for _, item := range items {
		byRef[item.Ref] = item
	}
	out := FacetCollectionsPage{Items: make([]FacetCollection, len(buckets)), More: more, Incomplete: incomplete}
	for i, b := range buckets {
		out.Items[i] = FacetCollection{ID: b.ID, Label: b.Label, Count: b.Count, CountLowerBound: b.CountLowerBound}
		if item, ok := byRef[refs[i]]; ok {
			out.Items[i].NewestItem = &item
		}
	}
	return out, nil
}

func (s *Service) numericFacetVisibility(ctx context.Context, lib core.LibraryID, policy *libraryfilter.Filter) (string, []any, error) {
	if policy.Passive() {
		return "", nil, nil
	}
	return s.policySQLForViewer(ctx, lib, policy, false, core.CatalogViewerID(ctx))
}

// numericViewerBuckets applies viewer rules after a fixed-size indexed probe.
// The newest candidate order provides the most recent visible representative
// for each discovered bucket. Counts from a truncated probe are lower bounds.
func numericViewerBuckets(ctx context.Context, db queryer, dialect store.Dialect, tally facetNumberTally, visibility string, visArgs []any, summary bool) ([]tallyFacetBucket, bool, error) {
	const maxCandidates = 5000
	join := "FROM candidates c CROSS JOIN plugin_items i WHERE i.item_ref=c.item_ref"
	if dialect == store.Postgres {
		join = "FROM candidates c CROSS JOIN LATERAL (SELECT * FROM plugin_items WHERE item_ref=c.item_ref LIMIT 1) i"
	}
	query := `WITH candidates AS MATERIALIZED (
SELECT item_ref,bucket,released,added_at,year FROM plugin_facet_number_member
WHERE ` + numericTallyScope + ` AND shift=0
ORDER BY released DESC,added_at DESC,year DESC,item_ref LIMIT ?
)
SELECT c.item_ref,c.bucket,CASE WHEN (` + visibility + `) THEN 1 ELSE 0 END
` + join + `
ORDER BY c.released DESC,c.added_at DESC,c.year DESC,c.item_ref`
	args := append(tally.args(), maxCandidates+1)
	rows, err := db.QueryContext(ctx, query, append(args, visArgs...)...)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()

	type candidate struct {
		ref string
		key int64
	}
	visible := make([]candidate, 0, maxCandidates)
	values := make(map[int64]*tallyFacetBucket)
	examined := 0
	incomplete := false
	for rows.Next() {
		examined++
		if examined > maxCandidates {
			incomplete = true
			break
		}
		var c candidate
		var shown int
		if err := rows.Scan(&c.ref, &c.key, &shown); err != nil {
			return nil, false, err
		}
		if shown == 0 {
			continue
		}
		visible = append(visible, c)
		b := values[c.key]
		if b == nil {
			value := tally.value(facetNumberRow{key: c.key})
			value.ref = c.ref
			b = &value
			values[c.key] = b
		}
		b.Count++
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	buckets := make([]tallyFacetBucket, 0, len(values))
	for _, b := range values {
		b.CountLowerBound = incomplete
		buckets = append(buckets, *b)
	}
	slices.SortFunc(buckets, func(a, b tallyFacetBucket) int {
		switch {
		case a.lo < b.lo:
			return -1
		case a.lo > b.lo:
			return 1
		default:
			return 0
		}
	})
	rangesEnabled := tally.kind == "int" || tally.kind == "float" || tally.kind == "rating" || tally.kind == "year"
	if summary && len(buckets) > 50 && rangesEnabled {
		ranges := tally.ranges(buckets[0].lo, buckets[len(buckets)-1].hi)
		for _, c := range visible {
			for i := range ranges {
				b := &ranges[i]
				if c.key >= b.lo && c.key <= b.hi {
					if b.Count == 0 {
						b.ref = c.ref
					}
					b.Count++
					b.CountLowerBound = incomplete
					break
				}
			}
		}
		buckets = slices.DeleteFunc(ranges, func(b tallyFacetBucket) bool { return b.Count == 0 })
	} else if summary {
		switch tally.kind {
		case "year", "date", "released", "decade", "date-decade":
			slices.Reverse(buckets)
		}
	}
	return buckets, incomplete, nil
}
