package vault

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

func TestListPageSortsAndPaginatesAllColumns(t *testing.T) {
	ctx := t.Context()
	db := store.OpenTest(t)
	now := time.Unix(1_700_000_000, 0)
	s, err := Open(ctx, Options{
		Dir: t.TempDir(),
		DB:  db,
		Now: func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	pl := s.(PageLister)

	putNZB := func(tag, name, source string, size int64, addedAt, lastUsedAt time.Time, uses int, health Health) Key {
		t.Helper()
		now = addedAt
		doc := strings.Replace(fixture, "aa@a", tag+"@a", 1)
		k, err := s.Put(ctx, PutRequest{
			NZB:     []byte(doc),
			Source:  source,
			Release: core.Release{ID: "rel-" + tag, IndexerID: source, Name: name, Size: size},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(ctx,
			`UPDATE vault_releases SET added=?, last_used=?, uses=?, health=? WHERE key=?`,
			addedAt.Unix(), lastUsedAt.Unix(), uses, health, k,
		); err != nil {
			t.Fatal(err)
		}
		return k
	}
	putTorrent := func(hash, name, source string, size int64, addedAt, lastUsedAt time.Time, uses int, health Health) Key {
		t.Helper()
		now = addedAt
		k, err := s.Put(ctx, PutRequest{
			Torrent: &Torrent{InfoHash: hash},
			Source:  source,
			Release: core.Release{ID: "rel-" + hash[:8], IndexerID: source, Name: name, Size: size},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(ctx,
			`UPDATE vault_releases SET added=?, last_used=?, uses=?, health=? WHERE key=?`,
			addedAt.Unix(), lastUsedAt.Unix(), uses, health, k,
		); err != nil {
			t.Fatal(err)
		}
		return k
	}

	base := time.Unix(1_700_000_000, 0)
	// Raw IDs intentionally invert display-name order: idx-z -> "Indexer A", idx-a -> "Indexer B".
	sourceNames := map[string]string{
		"idx-z": "Indexer A",
		"idx-a": "Indexer B",
	}

	kAlpha := putNZB("alpha", "alpha.Movie.2024", "idx-a", 3000, base.Add(1*time.Hour), base.Add(10*time.Hour), 5, HealthOK)
	kBeta := putTorrent("0123456789abcdef0123456789abcdef01234567", "Beta.Show.S01E01", "idx-z", 1000, base.Add(4*time.Hour), base.Add(20*time.Hour), 2, HealthDead)
	kEclair := putNZB("eclair", "Éclair.2025", "idx-deleted-1", 2000, base.Add(2*time.Hour), base.Add(20*time.Hour), 2, HealthUnknown)
	kGolf := putTorrent("111122223333444455556666777788889999aaaa", "golf.2019", "idx-deleted-2", 2500, base.Add(8*time.Hour), base.Add(12*time.Hour), 3, HealthOK)
	kUpload := putNZB("upload", "charlie.2023", "owner:upload", 5000, base.Add(3*time.Hour), base.Add(5*time.Hour), 9, HealthOK)
	kImport := putNZB("import", "Delta.2022", "import:folder", 4000, base.Add(5*time.Hour), base.Add(15*time.Hour), 1, HealthUnknown)
	kLegacy := putNZB("legacy", "echo.2021", LegacyAliasIndexer, 1000, base.Add(6*time.Hour), base.Add(2*time.Hour), 4, HealthOK)
	kBlank := putTorrent("fedcba9876543210fedcba9876543210fedcba98", "Foxtrot.2020", "", 6000, base.Add(7*time.Hour), base.Add(1*time.Hour), 0, HealthDead)

	allKeys := []Key{kAlpha, kBeta, kEclair, kGolf, kUpload, kImport, kLegacy, kBlank}

	collectPages := func(q ListQuery) []Entry {
		t.Helper()
		var out []Entry
		seen := make(map[Key]bool)
		cur := ""
		for pageNum := 0; pageNum < 20; pageNum++ {
			req := q
			req.Cursor = cur
			res, err := pl.ListPage(ctx, req)
			if err != nil {
				t.Fatalf("ListPage(sort=%s desc=%v page=%d): %v", q.Sort, q.Desc, pageNum, err)
			}
			for _, e := range res.Entries {
				if seen[e.Key] {
					t.Fatalf("duplicate key %s across pages for sort=%s desc=%v", e.Key, q.Sort, q.Desc)
				}
				seen[e.Key] = true
				out = append(out, e)
			}
			if res.NextCursor == "" {
				return out
			}
			cur = res.NextCursor
		}
		t.Fatalf("pagination did not terminate for sort=%s desc=%v", q.Sort, q.Desc)
		return nil
	}

	// Verify every sort column in both asc and desc across 2-row pages.
	sorts := []ListSort{
		SortLastUsed, SortName, SortKind, SortSize, SortAdded, SortUses, SortHealth, SortSource,
	}
	for _, sortBy := range sorts {
		for _, desc := range []bool{false, true} {
			got := collectPages(ListQuery{
				Sort:        sortBy,
				Desc:        desc,
				Limit:       2,
				SourceNames: sourceNames,
			})
			if len(got) != len(allKeys) {
				t.Fatalf("sort=%s desc=%v: got %d entries, want %d", sortBy, desc, len(got), len(allKeys))
			}
			for i := 1; i < len(got); i++ {
				prev, cur := got[i-1], got[i]
				if err := assertOrdered(sortBy, desc, prev, cur, sourceNames); err != nil {
					t.Fatalf("sort=%s desc=%v at %d: %v", sortBy, desc, i, err)
				}
			}
		}
	}

	// SortName asc uses UTF-8 byte order on accent-folded name_sort (C / BINARY) identically on SQLite and Postgres.
	gotNameAsc := collectPages(ListQuery{Sort: SortName, Desc: false, Limit: 2})
	wantNameOrder := []Key{kAlpha, kBeta, kUpload, kImport, kLegacy, kEclair, kBlank, kGolf}
	for i, want := range wantNameOrder {
		if gotNameAsc[i].Key != want {
			t.Fatalf("SortName asc[%d] = %s (%q), want %s", i, gotNameAsc[i].Key, gotNameAsc[i].Name, want)
		}
	}

	// Default empty sort uses SortLastUsed; verify most-recent-first when Desc=true.
	gotDefault := collectPages(ListQuery{Desc: true, Limit: 3})
	if len(gotDefault) != len(allKeys) {
		t.Fatalf("default sort returned %d entries, want %d", len(gotDefault), len(allKeys))
	}
	if gotDefault[0].LastUsed.Unix() != base.Add(20*time.Hour).Unix() || gotDefault[len(gotDefault)-1].Key != kBlank {
		t.Fatalf("default sort order wrong: first=%s (%v), last=%s (%v)",
			gotDefault[0].Name, gotDefault[0].LastUsed, gotDefault[len(gotDefault)-1].Name, gotDefault[len(gotDefault)-1].LastUsed)
	}

	// SortSource asc puts "" < "imported" < "indexer a" < "indexer b" < "legacy cache" < "removed indexer" (2 merged sources by key) < "uploaded".
	gotSrcAsc := collectPages(ListQuery{Sort: SortSource, Desc: false, Limit: 2, SourceNames: sourceNames})
	removedFirst, removedSecond := kEclair, kGolf
	if string(removedSecond) < string(removedFirst) {
		removedFirst, removedSecond = removedSecond, removedFirst
	}
	wantSrcOrder := []Key{kBlank, kImport, kBeta, kAlpha, kLegacy, removedFirst, removedSecond, kUpload}
	for i, want := range wantSrcOrder {
		if gotSrcAsc[i].Key != want {
			t.Fatalf("SortSource asc[%d] = %s (source=%q), want %s", i, gotSrcAsc[i].Key, gotSrcAsc[i].Source, want)
		}
	}

	// Filtering combined with sort and pagination (including SortSource and filtered SortLastUsed).
	okHealth := HealthOK
	gotFiltered := collectPages(ListQuery{Kind: KindUsenet, Health: &okHealth, Sort: SortSize, Desc: true, Limit: 1})
	wantFiltered := []Key{kUpload, kAlpha, kLegacy}
	if len(gotFiltered) != len(wantFiltered) {
		t.Fatalf("filtered count=%d, want %d", len(gotFiltered), len(wantFiltered))
	}
	for i, want := range wantFiltered {
		if gotFiltered[i].Key != want {
			t.Fatalf("filtered[%d]=%s, want %s", i, gotFiltered[i].Key, want)
		}
	}

	gotFilteredLastUsed := collectPages(ListQuery{Kind: KindUsenet, Health: &okHealth, Sort: SortLastUsed, Desc: true, Limit: 1})
	wantFilteredLastUsed := []Key{kAlpha, kUpload, kLegacy}
	if len(gotFilteredLastUsed) != len(wantFilteredLastUsed) {
		t.Fatalf("filtered lastUsed count=%d, want %d", len(gotFilteredLastUsed), len(wantFilteredLastUsed))
	}
	for i, want := range wantFilteredLastUsed {
		if gotFilteredLastUsed[i].Key != want {
			t.Fatalf("filtered lastUsed[%d]=%s, want %s", i, gotFilteredLastUsed[i].Key, want)
		}
	}

	gotFilteredSrc := collectPages(ListQuery{Kind: KindUsenet, Sort: SortSource, Desc: false, Limit: 2, SourceNames: sourceNames})
	wantFilteredSrc := []Key{kImport, kAlpha, kLegacy, kEclair, kUpload}
	if len(gotFilteredSrc) != len(wantFilteredSrc) {
		t.Fatalf("filtered source count=%d, want %d", len(gotFilteredSrc), len(wantFilteredSrc))
	}
	for i, want := range wantFilteredSrc {
		if gotFilteredSrc[i].Key != want {
			t.Fatalf("filtered source[%d]=%s, want %s", i, gotFilteredSrc[i].Key, want)
		}
	}

	// Invalid cursor and sort-mismatched cursor return ErrInvalidCursor.
	if _, err := pl.ListPage(ctx, ListQuery{Sort: SortLastUsed, Desc: true, Cursor: "not-valid-base64!!!"}); err != ErrInvalidCursor {
		t.Fatalf("bad cursor err=%v, want ErrInvalidCursor", err)
	}
	page1, err := pl.ListPage(ctx, ListQuery{Sort: SortLastUsed, Desc: true, Limit: 2})
	if err != nil || page1.NextCursor == "" {
		t.Fatalf("page1 err=%v next=%q", err, page1.NextCursor)
	}
	if _, err := pl.ListPage(ctx, ListQuery{Sort: SortName, Desc: false, Cursor: page1.NextCursor}); err != ErrInvalidCursor {
		t.Fatalf("mismatched sort cursor err=%v, want ErrInvalidCursor", err)
	}
	if _, err := pl.ListPage(ctx, ListQuery{Sort: SortLastUsed, Desc: false, Cursor: page1.NextCursor}); err != ErrInvalidCursor {
		t.Fatalf("mismatched dir cursor err=%v, want ErrInvalidCursor", err)
	}
	if _, err := pl.ListPage(ctx, ListQuery{Sort: SortSource, Desc: false, Cursor: page1.NextCursor}); err != ErrInvalidCursor {
		t.Fatalf("mismatched source cursor err=%v, want ErrInvalidCursor", err)
	}
}

func TestListPageNonASCIIBackfillMatchesWritePath(t *testing.T) {
	ctx := t.Context()
	// Open at migration ceiling vault/8 so pre-existing rows exist before migration 9 runs.
	db, err := store.OpenMemory(store.WithMigrationCeiling(ctx, map[string]int{"vault": 8}))
	if err != nil {
		t.Fatalf("open pre-v9 test db: %v", err)
	}
	t.Cleanup(func() { db.Close() })

	backfillNames := []string{
		"Amélie.Backfill.2024",
		"Éclair.Backfill.2024",
		"Über.Backfill.2023",
		"Ångström.Backfill.2022",
		"Alpha.Backfill.2021",
		"Straße.Backfill.2021",
		"ВОЙНА.Backfill.2020",
		"Ωμέγα.Backfill.2019",
	}
	baseTS := int64(1_700_000_000)
	for i, name := range backfillNames {
		k := Key(fmt.Sprintf("%064x", i+1))
		if _, err := db.ExecContext(ctx,
			`INSERT INTO vault_releases(key,kind,name,title_key,tmdb,year,season,episode,size,segments,pack,off,len,crc,holders,source,added,last_used,private,profile_fp,info)
			 VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			k, KindUsenet, name, "title", 0, 2024, 0, 0, 1024, 1, "p0", 0, 10, 1, "n1", "idx-a", baseTS+int64(i), baseTS+int64(i), 0, "", "{}",
		); err != nil {
			t.Fatalf("seed pre-v9 row %q: %v", name, err)
		}
	}

	// Apply migration 9 (batched backfill on both SQLite and Postgres).
	if err := store.Migrate(ctx, db); err != nil {
		t.Fatalf("migrate to v9: %v", err)
	}

	s, err := Open(ctx, Options{
		Dir: t.TempDir(),
		DB:  db,
		Now: func() time.Time { return time.Unix(baseTS+1000, 0) },
	})
	if err != nil {
		t.Fatal(err)
	}
	pl := s.(PageLister)
	lister := s.(Lister)

	// Write matching live rows via the normal Put write path.
	liveNames := []string{
		"Amélie.Live.2025",
		"Éclair.Live.2025",
		"Über.Live.2025",
		"Ångström.Live.2025",
		"alpha.Live.2025",
		"Straße.Live.2025",
		"ВОЙНА.Live.2025",
		"Ωμέγα.Live.2025",
	}
	for i, name := range liveNames {
		tag := fmt.Sprintf("live%d", i)
		doc := strings.Replace(fixture, "aa@a", tag+"@a", 1)
		if _, err := s.Put(ctx, PutRequest{
			NZB:     []byte(doc),
			Source:  "idx-a",
			Release: core.Release{ID: "rel-" + tag, IndexerID: "idx-a", Name: name, Size: 2048},
		}); err != nil {
			t.Fatalf("Put(%q): %v", name, err)
		}
	}

	// Stored name_sort must equal foldNameSort(name) for EVERY backfilled and live row on both DBs.
	assertAllNameSort := func(q interface {
		QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	}, label string) {
		t.Helper()
		rows, err := q.QueryContext(ctx, `SELECT name, name_sort FROM vault_releases WHERE dead=0`)
		if err != nil {
			t.Fatalf("%s: %v", label, err)
		}
		defer rows.Close()
		var n int
		for rows.Next() {
			var name, nameSort string
			if err := rows.Scan(&name, &nameSort); err != nil {
				t.Fatal(err)
			}
			if want := foldNameSort(name); nameSort != want {
				t.Fatalf("%s: name_sort(%q) = %q, want %q", label, name, nameSort, want)
			}
			n++
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		if n != len(backfillNames)+len(liveNames) {
			t.Fatalf("%s: checked %d rows, want %d", label, n, len(backfillNames)+len(liveNames))
		}
	}
	assertAllNameSort(db, "post-migrate")

	// Also exercise SQLite multi-batch termination (partial final batch and exact multiple) in a rolled-back tx.
	if store.DialectOf(db) == store.SQLite {
		for _, batchSize := range []int{5, 7} {
			tx, err := db.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := tx.ExecContext(ctx, `UPDATE vault_releases SET name_sort=''`); err != nil {
				tx.Rollback()
				t.Fatal(err)
			}
			if err := backfillVaultNameSortSQLite(ctx, tx, batchSize); err != nil {
				tx.Rollback()
				t.Fatalf("batched backfill(batchSize=%d): %v", batchSize, err)
			}
			assertAllNameSort(tx, fmt.Sprintf("batchSize=%d", batchSize))
			tx.Rollback()
		}
	}

	// Accent-insensitive and Unicode searches must match BOTH backfilled and newly written rows.
	searches := []struct {
		q    string
		want []string
	}{
		{"amelie", []string{"Amélie.Backfill.2024", "Amélie.Live.2025"}},
		{"Amélie", []string{"Amélie.Backfill.2024", "Amélie.Live.2025"}},
		{"eclair", []string{"Éclair.Backfill.2024", "Éclair.Live.2025"}},
		{"éclair", []string{"Éclair.Backfill.2024", "Éclair.Live.2025"}},
		{"uber", []string{"Über.Backfill.2023", "Über.Live.2025"}},
		{"über", []string{"Über.Backfill.2023", "Über.Live.2025"}},
		{"angstrom", []string{"Ångström.Backfill.2022", "Ångström.Live.2025"}},
		{"ångström", []string{"Ångström.Backfill.2022", "Ångström.Live.2025"}},
		{"strasse", []string{"Straße.Backfill.2021", "Straße.Live.2025"}},
		{"straße", []string{"Straße.Backfill.2021", "Straße.Live.2025"}},
		{"alpha", []string{"Alpha.Backfill.2021", "alpha.Live.2025"}},
		{"война", []string{"ВОЙНА.Backfill.2020", "ВОЙНА.Live.2025"}},
		{"ωμεγα", []string{"Ωμέγα.Backfill.2019", "Ωμέγα.Live.2025"}},
		{"ωμέγα", []string{"Ωμέγα.Backfill.2019", "Ωμέγα.Live.2025"}},
	}
	for _, tc := range searches {
		res, err := pl.ListPage(ctx, ListQuery{Q: tc.q, Sort: SortName, Desc: false, Limit: 20})
		if err != nil {
			t.Fatalf("ListPage(q=%q): %v", tc.q, err)
		}
		got := make([]string, len(res.Entries))
		for i, e := range res.Entries {
			got[i] = e.Name
		}
		if !slices.Equal(got, tc.want) {
			t.Fatalf("ListPage(q=%q) = %v, want %v", tc.q, got, tc.want)
		}
	}

	// Legacy Lister.List and SortSource search must also match accent-insensitively on both backfilled and live rows.
	for _, q := range []string{"amelie", "éclair"} {
		legacyMatches, err := lister.List(ctx, q, "", nil, 20, "")
		if err != nil {
			t.Fatalf("List(q=%q): %v", q, err)
		}
		if len(legacyMatches) != 2 {
			t.Fatalf("List(q=%q) returned %d rows, want 2", q, len(legacyMatches))
		}
		srcMatches, err := pl.ListPage(ctx, ListQuery{Q: q, Sort: SortSource, Desc: false, Limit: 20, SourceNames: map[string]string{"idx-a": "Indexer A"}})
		if err != nil {
			t.Fatalf("ListPage(sort=source, q=%q): %v", q, err)
		}
		if len(srcMatches.Entries) != 2 {
			t.Fatalf("ListPage(sort=source, q=%q) returned %d rows, want 2", q, len(srcMatches.Entries))
		}
	}

	// Full SortName pagination (asc & desc, limit=2) must interleave backfilled and live rows identically.
	wantAsc := []string{
		"Alpha.Backfill.2021",
		"alpha.Live.2025",
		"Amélie.Backfill.2024",
		"Amélie.Live.2025",
		"Ångström.Backfill.2022",
		"Ångström.Live.2025",
		"Éclair.Backfill.2024",
		"Éclair.Live.2025",
		"Straße.Backfill.2021",
		"Straße.Live.2025",
		"Über.Backfill.2023",
		"Über.Live.2025",
		"Ωμέγα.Backfill.2019",
		"Ωμέγα.Live.2025",
		"ВОЙНА.Backfill.2020",
		"ВОЙНА.Live.2025",
	}
	for _, desc := range []bool{false, true} {
		var got []string
		cur := ""
		for page := 0; page < 20; page++ {
			res, err := pl.ListPage(ctx, ListQuery{Sort: SortName, Desc: desc, Limit: 2, Cursor: cur})
			if err != nil {
				t.Fatalf("SortName desc=%v page=%d: %v", desc, page, err)
			}
			for _, e := range res.Entries {
				got = append(got, e.Name)
			}
			if res.NextCursor == "" {
				break
			}
			cur = res.NextCursor
		}
		want := slices.Clone(wantAsc)
		if desc {
			slices.Reverse(want)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("SortName desc=%v:\n got: %v\nwant: %v", desc, got, want)
		}
	}
}

func assertOrdered(sortBy ListSort, desc bool, a, b Entry, names map[string]string) error {
	var cmp int
	switch sortBy {
	case SortLastUsed:
		cmp = compareInt64(a.LastUsed.Unix(), b.LastUsed.Unix())
	case SortAdded:
		cmp = compareInt64(a.Added.Unix(), b.Added.Unix())
	case SortSize:
		cmp = compareInt64(a.Size, b.Size)
	case SortUses:
		cmp = compareInt64(int64(a.Uses), int64(b.Uses))
	case SortHealth:
		cmp = compareInt64(int64(a.Health), int64(b.Health))
	case SortKind:
		cmp = strings.Compare(string(a.Kind), string(b.Kind))
	case SortName:
		cmp = strings.Compare(foldNameSort(a.Name), foldNameSort(b.Name))
	case SortSource:
		cmp = strings.Compare(sourceSortKey(a.Source, names), sourceSortKey(b.Source, names))
	}
	if cmp == 0 {
		cmp = strings.Compare(string(a.Key), string(b.Key))
	}
	if desc && cmp <= 0 {
		return fmt.Errorf("expected %s > %s", a.Key, b.Key)
	}
	if !desc && cmp >= 0 {
		return fmt.Errorf("expected %s < %s", a.Key, b.Key)
	}
	return nil
}

func compareInt64(a, b int64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	default:
		return 0
	}
}

func explainListPlan(t *testing.T, ctx context.Context, db *sql.DB, query string, args ...any) string {
	t.Helper()
	if store.DialectOf(db) == store.Postgres {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if _, err := tx.ExecContext(ctx, `SET LOCAL enable_seqscan = off`); err != nil {
			t.Fatal(err)
		}
		rows, err := tx.QueryContext(ctx, "EXPLAIN "+query, args...)
		if err != nil {
			t.Fatalf("EXPLAIN failed: %v\nSQL: %s", err, query)
		}
		defer rows.Close()
		var lines []string
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				t.Fatal(err)
			}
			lines = append(lines, line)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return strings.Join(lines, "\n")
	}
	rows, err := db.QueryContext(ctx, "EXPLAIN QUERY PLAN "+query, args...)
	if err != nil {
		t.Fatalf("EXPLAIN QUERY PLAN failed: %v\nSQL: %s", err, query)
	}
	defer rows.Close()
	var details []string
	for rows.Next() {
		var id, parent, notused int
		var detail string
		if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
			t.Fatal(err)
		}
		details = append(details, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return strings.Join(details, " | ")
}

func assertListPlan(t *testing.T, isPG bool, label, plan, wantIndex string, requireSeek bool) {
	t.Helper()
	if isPG {
		for _, line := range strings.Split(plan, "\n") {
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "Sort ") || strings.Contains(trimmed, "->  Sort ") || strings.Contains(trimmed, "Incremental Sort") {
				t.Fatalf("%s used Postgres Sort node:\n%s", label, plan)
			}
		}
		if strings.Contains(plan, "ether_search_lower") || strings.Contains(plan, "namematch_fold") {
			t.Fatalf("%s evaluated a fold function per row instead of stored name_sort:\n%s", label, plan)
		}
		if !strings.Contains(plan, wantIndex) {
			t.Fatalf("%s did not use index %s:\n%s", label, wantIndex, plan)
		}
		if !strings.Contains(plan, "Index Scan") && !strings.Contains(plan, "Index Only Scan") {
			t.Fatalf("%s did not use an index scan:\n%s", label, plan)
		}
		if requireSeek && !strings.Contains(plan, "Index Cond:") {
			t.Fatalf("%s did not push seek predicate into Index Cond:\n%s", label, plan)
		}
		return
	}
	if strings.Contains(plan, "TEMP B-TREE") {
		t.Fatalf("%s used TEMP B-TREE: %s", label, plan)
	}
	if !strings.Contains(plan, wantIndex) {
		t.Fatalf("%s did not use index %s: %s", label, wantIndex, plan)
	}
	if requireSeek {
		if !strings.Contains(plan, "SEARCH") || strings.Contains(plan, "SCAN ") {
			t.Fatalf("%s expected index SEARCH (not SCAN): %s", label, plan)
		}
	}
}

func TestListPageUsesIndexesWithoutTempSort(t *testing.T) {
	ctx := t.Context()
	db := store.OpenTest(t)
	s, err := Open(ctx, Options{Dir: t.TempDir(), DB: db})
	if err != nil {
		t.Fatal(err)
	}
	lib := s.(*library)
	isPG := store.DialectOf(db) == store.Postgres

	sampleCursor := func(sortBy ListSort, desc bool) string {
		t.Helper()
		c := listCursor{Sort: sortBy, Desc: desc, Key: "deadbeef00000000000000000000000000000000"}
		switch sortBy {
		case SortLastUsed, SortAdded:
			c.Int = 1_700_000_000
		case SortSize:
			c.Int = 1024
		case SortUses:
			c.Int = 5
		case SortHealth:
			c.Int = int64(HealthOK)
		case SortKind:
			c.Str = string(KindUsenet)
		case SortName:
			c.Str = "middle.release.2024"
		}
		tok, err := encodeListCursor(c)
		if err != nil {
			t.Fatal(err)
		}
		return tok
	}

	indexedSorts := []struct {
		sort  ListSort
		index string
	}{
		{SortLastUsed, "vault_list_last_used"},
		{SortAdded, "vault_list_added"},
		{SortSize, "vault_list_size"},
		{SortName, "vault_list_name"},
		{SortUses, "vault_list_uses"},
		{SortKind, "vault_list_kind"},
		{SortHealth, "vault_list_health"},
	}

	searchQueries := []string{"", "éclair"}

	for _, tc := range indexedSorts {
		for _, searchQ := range searchQueries {
			for _, desc := range []bool{true, false} {
				for _, withCursor := range []bool{false, true} {
					cur := ""
					if withCursor {
						cur = sampleCursor(tc.sort, desc)
					}
					query, args, _, _, err := lib.buildListPageQuery(ListQuery{
						Q:      searchQ,
						Sort:   tc.sort,
						Desc:   desc,
						Limit:  50,
						Cursor: cur,
					})
					if err != nil {
						t.Fatalf("buildListPageQuery(%s, q=%q, desc=%v, cursor=%v): %v", tc.sort, searchQ, desc, withCursor, err)
					}
					plan := explainListPlan(t, ctx, db, query, args...)
					label := fmt.Sprintf("sort=%s q=%q desc=%v cursor=%v", tc.sort, searchQ, desc, withCursor)
					assertListPlan(t, isPG, label, plan, tc.index, withCursor)
				}
			}
		}
	}

	// SortSource: loose index skip-scan for distinct sources + per-source bucket walk (with and without q).
	firstPlan := explainListPlan(t, ctx, db, distinctSourceFirstSQL)
	assertListPlan(t, isPG, "SortSource distinctSources first", firstPlan, "vault_list_source", false)
	nextPlan := explainListPlan(t, ctx, db, distinctSourceNextSQL, "idx-a")
	assertListPlan(t, isPG, "SortSource distinctSources next", nextPlan, "vault_list_source", true)
	for _, searchQ := range searchQueries {
		for _, desc := range []bool{false, true} {
			for _, afterKey := range []Key{"", "deadbeef00000000000000000000000000000000"} {
				query, args := lib.buildSourceBucketQuery("idx-a", afterKey, ListQuery{
					Q:     searchQ,
					Sort:  SortSource,
					Desc:  desc,
					Limit: 50,
				}, 51)
				plan := explainListPlan(t, ctx, db, query, args...)
				label := fmt.Sprintf("sort=source q=%q desc=%v afterKey=%v", searchQ, desc, afterKey != "")
				assertListPlan(t, isPG, label, plan, "vault_list_source", true)
			}
		}
	}

	// Filtered lastUsed sorts (kind, health, kind+health, with and without q) must use composite indexes without temp sort.
	okHealth := HealthOK
	filteredCases := []struct {
		name   string
		kind   Kind
		health *Health
		index  string
	}{
		{"kind+lastUsed", KindUsenet, nil, "vault_list_kind_last_used"},
		{"health+lastUsed", "", &okHealth, "vault_list_health_last_used"},
		{"kind+health+lastUsed", KindUsenet, &okHealth, "vault_list_kind_health_last_used"},
	}
	for _, fc := range filteredCases {
		for _, searchQ := range searchQueries {
			for _, desc := range []bool{true, false} {
				for _, withCursor := range []bool{false, true} {
					cur := ""
					if withCursor {
						cur = sampleCursor(SortLastUsed, desc)
					}
					query, args, _, _, err := lib.buildListPageQuery(ListQuery{
						Q:      searchQ,
						Kind:   fc.kind,
						Health: fc.health,
						Sort:   SortLastUsed,
						Desc:   desc,
						Limit:  50,
						Cursor: cur,
					})
					if err != nil {
						t.Fatalf("buildListPageQuery(%s, q=%q, desc=%v, cursor=%v): %v", fc.name, searchQ, desc, withCursor, err)
					}
					plan := explainListPlan(t, ctx, db, query, args...)
					label := fmt.Sprintf("%s q=%q desc=%v cursor=%v", fc.name, searchQ, desc, withCursor)
					assertListPlan(t, isPG, label, plan, fc.index, true)
				}
			}
		}
	}
}
