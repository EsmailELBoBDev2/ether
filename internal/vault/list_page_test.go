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
	// Open at migration ceiling vault/8 so pre-existing rows exist before migrations 9 & 10 run.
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

	// Apply migrations 9 (name_sort backfill + B-tree indexes) and 10 (trigram search indexes).
	if err := store.Migrate(ctx, db); err != nil {
		t.Fatalf("migrate to latest: %v", err)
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

func explainListPlanWithSeqScan(t *testing.T, ctx context.Context, db *sql.DB, seqScan bool, query string, args ...any) string {
	t.Helper()
	if store.DialectOf(db) == store.Postgres {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		mode := "off"
		if seqScan {
			mode = "on"
		}
		if _, err := tx.ExecContext(ctx, "SET LOCAL enable_seqscan = "+mode); err != nil {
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

func explainListPlan(t *testing.T, ctx context.Context, db *sql.DB, query string, args ...any) string {
	t.Helper()
	return explainListPlanWithSeqScan(t, ctx, db, false, query, args...)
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

func sampleListCursor(t *testing.T, sortBy ListSort, desc bool) string {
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

func TestListPageUsesIndexesWithoutTempSort(t *testing.T) {
	ctx := t.Context()
	db := store.OpenTest(t)
	s, err := Open(ctx, Options{Dir: t.TempDir(), DB: db})
	if err != nil {
		t.Fatal(err)
	}
	lib := s.(*library)
	isPG := store.DialectOf(db) == store.Postgres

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

	// Empty q and short (<3 char) exact-fallback queries walk the sort indexes without temp sort.
	// 3+ char trigram-indexed plans (with seqscan enabled) are verified in TestListPageSearchTrigramPlansWithSeqScanEnabled.
	searchQueries := []string{"", "é"}

	for _, tc := range indexedSorts {
		for _, searchQ := range searchQueries {
			for _, desc := range []bool{true, false} {
				for _, withCursor := range []bool{false, true} {
					cur := ""
					if withCursor {
						cur = sampleListCursor(t, tc.sort, desc)
					}
					query, args, _, _, err := lib.buildListPageQuery(ctx, ListQuery{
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

	// SortSource: loose index skip-scan for distinct sources + per-source bucket walk (with and without short q).
	firstPlan := explainListPlan(t, ctx, db, distinctSourceFirstSQL)
	assertListPlan(t, isPG, "SortSource distinctSources first", firstPlan, "vault_list_source", false)
	nextPlan := explainListPlan(t, ctx, db, distinctSourceNextSQL, "idx-a")
	assertListPlan(t, isPG, "SortSource distinctSources next", nextPlan, "vault_list_source", true)
	for _, searchQ := range searchQueries {
		for _, desc := range []bool{false, true} {
			for _, afterKey := range []Key{"", "deadbeef00000000000000000000000000000000"} {
				query, args, err := lib.buildSourceBucketQuery(ctx, "idx-a", afterKey, ListQuery{
					Q:     searchQ,
					Sort:  SortSource,
					Desc:  desc,
					Limit: 50,
				}, 51)
				if err != nil {
					t.Fatalf("buildSourceBucketQuery(q=%q, desc=%v): %v", searchQ, desc, err)
				}
				plan := explainListPlan(t, ctx, db, query, args...)
				label := fmt.Sprintf("sort=source q=%q desc=%v afterKey=%v", searchQ, desc, afterKey != "")
				assertListPlan(t, isPG, label, plan, "vault_list_source", true)
			}
		}
	}

	// Filtered lastUsed sorts (kind, health, kind+health, with and without short q) must use composite indexes without temp sort.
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
						cur = sampleListCursor(t, SortLastUsed, desc)
					}
					query, args, _, _, err := lib.buildListPageQuery(ctx, ListQuery{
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

func assertTrigramSearchPlan(t *testing.T, isPG bool, label, plan string) {
	t.Helper()
	if isPG {
		if strings.Contains(plan, "Seq Scan") {
			t.Fatalf("%s fell back to Postgres Seq Scan with seqscan enabled:\n%s", label, plan)
		}
		if strings.Contains(plan, "ether_search_lower") || strings.Contains(plan, "namematch_fold") {
			t.Fatalf("%s evaluated a fold function per row:\n%s", label, plan)
		}
		if !strings.Contains(plan, "vault_list_name_trgm") {
			t.Fatalf("%s did not use pg_trgm index vault_list_name_trgm:\n%s", label, plan)
		}
		return
	}
	if !strings.Contains(plan, "VIRTUAL TABLE INDEX") {
		t.Fatalf("%s did not use SQLite FTS5 trigram index: %s", label, plan)
	}
	if !strings.Contains(plan, "SEARCH vault_releases USING INTEGER PRIMARY KEY (rowid=?)") {
		t.Fatalf("%s did not probe vault_releases by rowid from FTS5: %s", label, plan)
	}
	if strings.Contains(plan, "SCAN vault_releases ") {
		t.Fatalf("%s scanned vault_releases instead of driving from FTS5: %s", label, plan)
	}
}

func TestListPageSearchTrigramPlansWithSeqScanEnabled(t *testing.T) {
	ctx := t.Context()
	db := store.OpenTest(t)
	base := time.Unix(1_700_000_000, 0)
	s, err := Open(ctx, Options{
		Dir: t.TempDir(),
		DB:  db,
		Now: func() time.Time { return base },
	})
	if err != nil {
		t.Fatal(err)
	}
	lib := s.(*library)
	pl := s.(PageLister)
	lister := s.(Lister)
	isPG := store.DialectOf(db) == store.Postgres

	// Seed 4,000 evenly distributed filler rows so Postgres with enable_seqscan = on
	// and SQLite both have realistic table/index statistics.
	const fillerCount = 4000
	sources := []string{"idx-a", "idx-b", "idx-c", "idx-d"}
	kinds := []Kind{KindUsenet, KindTorrent}
	healths := []Health{HealthUnknown, HealthOK, HealthDead}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	stmt, err := tx.PrepareContext(ctx,
		`INSERT INTO vault_releases(key,kind,name,name_sort,title_key,tmdb,year,season,episode,size,segments,pack,off,len,crc,holders,source,added,last_used,uses,health,private,profile_fp,info)
		 VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`)
	if err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	startTS := base.Unix() - (fillerCount/2)*60
	for i := 0; i < fillerCount; i++ {
		k := Key(fmt.Sprintf("%064x", i+1))
		name := fmt.Sprintf("%c.Item.%05d.Series.1080p", 'A'+rune(i%26), i)
		ts := startTS + int64(i)*60
		if _, err := stmt.ExecContext(ctx,
			k, kinds[i%len(kinds)], name, foldNameSort(name), "title", 0, 2024, 0, 0,
			int64(i+1), 1, "p0", 0, 10, 1, "n1", sources[i%len(sources)], ts, ts, i%12, healths[i%len(healths)], 0, "", "{}",
		); err != nil {
			stmt.Close()
			tx.Rollback()
			t.Fatalf("seed filler %d: %v", i, err)
		}
	}
	if err := stmt.Close(); err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	// Insert rare target rows through the live Put write path (exercises FTS5 triggers + PG GIN maintenance).
	targets := []struct {
		tag    string
		name   string
		source string
	}{
		{"zxq1", "ZxqNeedle.Alpha.2025", "idx-a"},
		{"zxq2", "ZxqNeedle.Beta.2024", "idx-b"},
		{"eclair", "Éclair.Rare_Tag.2025", "idx-a"},
		{"short", "Q9.Short_Hit.100%.2025", "idx-a"},
		{"cyrillic", "ВОЙНА.Rare.2025", "idx-a"},
		{"greek", "Ωμέγα.Rare.2025", "idx-a"},
	}
	targetKeys := make(map[string]Key, len(targets))
	for _, tc := range targets {
		doc := strings.Replace(fixture, "aa@a", tc.tag+"@a", 1)
		k, err := s.Put(ctx, PutRequest{
			NZB:     []byte(doc),
			Source:  tc.source,
			Release: core.Release{ID: "rel-" + tc.tag, IndexerID: tc.source, Name: tc.name, Size: 2048},
		})
		if err != nil {
			t.Fatalf("Put(%q): %v", tc.name, err)
		}
		targetKeys[tc.tag] = k
	}

	if _, err := db.ExecContext(ctx, `ANALYZE vault_releases`); err != nil {
		t.Fatalf("ANALYZE vault_releases: %v", err)
	}

	pgHasTrgm := false
	if isPG {
		var err error
		pgHasTrgm, err = store.PostgresIndexValid(ctx, db, "vault_list_name_trgm")
		if err != nil {
			t.Fatalf("check vault_list_name_trgm: %v", err)
		}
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

	// Verify longestLiteralRun extraction used to pick the SQLite FTS5 probe term.
	for _, tc := range []struct {
		in    string
		term  string
		runes int
	}{
		{"h_264", "264", 3},
		{"rare_tag", "rare", 4},
		{"100%", "100", 3},
		{"a_b", "a", 1},
		{"___", "", 0},
		{foldNameSort("é_éclair"), "eclair", 6},
		{"аб_война", "война", 5},
	} {
		gotTerm, gotRunes := longestLiteralRun(tc.in)
		if gotTerm != tc.term || gotRunes != tc.runes {
			t.Fatalf("longestLiteralRun(%q) = (%q, %d), want (%q, %d)", tc.in, gotTerm, gotRunes, tc.term, tc.runes)
		}
	}

	// 1. Selective 3+ char search queries MUST use the trigram index with seqscan enabled.
	if !isPG || pgHasTrgm {
		trigramQueries := []string{"zxqneedle", "éclair", "rare_tag"}
		if !isPG {
			trigramQueries = append(trigramQueries, "война", "ωμέγα")
		}
		for _, searchQ := range trigramQueries {
			for _, tc := range indexedSorts {
				for _, desc := range []bool{true, false} {
					for _, withCursor := range []bool{false, true} {
						cur := ""
						if withCursor {
							cur = sampleListCursor(t, tc.sort, desc)
						}
						query, args, _, _, err := lib.buildListPageQuery(ctx, ListQuery{
							Q:      searchQ,
							Sort:   tc.sort,
							Desc:   desc,
							Limit:  50,
							Cursor: cur,
						})
						if err != nil {
							t.Fatalf("buildListPageQuery(%s, q=%q): %v", tc.sort, searchQ, err)
						}
						plan := explainListPlanWithSeqScan(t, ctx, db, true, query, args...)
						label := fmt.Sprintf("trigram sort=%s q=%q desc=%v cursor=%v", tc.sort, searchQ, desc, withCursor)
						assertTrigramSearchPlan(t, isPG, label, plan)
					}
				}
			}
			if !isPG {
				// On SQLite, selective SortSource computes the FTS match set once per request.
				sp, err := lib.resolveSearchPlan(ctx, searchQ)
				if err != nil {
					t.Fatalf("resolveSearchPlan(q=%q): %v", searchQ, err)
				}
				if !sp.useFTS {
					t.Fatalf("resolveSearchPlan(q=%q).useFTS = false, want true", searchQ)
				}
				srcSQL, srcArgs := lib.buildSourceFTSSearchQuery(sp, ListQuery{Q: searchQ, Sort: SortSource, Limit: 50})
				srcPlan := explainListPlanWithSeqScan(t, ctx, db, true, srcSQL, srcArgs...)
				assertTrigramSearchPlan(t, false, fmt.Sprintf("trigram sort=source single-shot q=%q", searchQ), srcPlan)
			} else {
				for _, desc := range []bool{false, true} {
					for _, afterKey := range []Key{"", "deadbeef00000000000000000000000000000000"} {
						query, args, err := lib.buildSourceBucketQuery(ctx, "idx-a", afterKey, ListQuery{
							Q:     searchQ,
							Sort:  SortSource,
							Desc:  desc,
							Limit: 50,
						}, 51)
						if err != nil {
							t.Fatalf("buildSourceBucketQuery(q=%q): %v", searchQ, err)
						}
						plan := explainListPlanWithSeqScan(t, ctx, db, true, query, args...)
						label := fmt.Sprintf("trigram sort=source q=%q desc=%v afterKey=%v", searchQ, desc, afterKey != "")
						assertTrigramSearchPlan(t, true, label, plan)
					}
				}
			}
			listSQL, listArgs, err := lib.buildListQuery(ctx, searchQ, "", nil, 50, "")
			if err != nil {
				t.Fatalf("buildListQuery(q=%q): %v", searchQ, err)
			}
			listPlan := explainListPlanWithSeqScan(t, ctx, db, true, listSQL, listArgs...)
			assertTrigramSearchPlan(t, isPG, fmt.Sprintf("trigram List q=%q", searchQ), listPlan)
		}
	}

	// 2. Common (>= probe limit), non-selective wildcard, and short (<3 char) queries MUST
	// fall back to plain LIKE over the sort/source index on SQLite (never driving from FTS5).
	if !isPG {
		fallbackQueries := []string{"1080p", "series", "h_1080p", "q9", "é", "a_b", "___"}
		for _, fbQ := range fallbackQueries {
			for _, tc := range indexedSorts {
				query, args, _, _, err := lib.buildListPageQuery(ctx, ListQuery{
					Q:     fbQ,
					Sort:  tc.sort,
					Desc:  true,
					Limit: 50,
				})
				if err != nil {
					t.Fatal(err)
				}
				plan := explainListPlanWithSeqScan(t, ctx, db, true, query, args...)
				if strings.Contains(plan, "vault_releases_fts") || strings.Contains(plan, "VIRTUAL TABLE") {
					t.Fatalf("fallback q=%q sort=%s unexpectedly used FTS5: %s", fbQ, tc.sort, plan)
				}
				assertListPlan(t, false, fmt.Sprintf("fallback q=%q sort=%s", fbQ, tc.sort), plan, tc.index, false)
			}
			sp, err := lib.resolveSearchPlan(ctx, fbQ)
			if err != nil {
				t.Fatalf("resolveSearchPlan(q=%q): %v", fbQ, err)
			}
			if sp.useFTS {
				t.Fatalf("fallback q=%q unexpectedly selected FTS5", fbQ)
			}
			srcSQL, srcArgs, err := lib.buildSourceBucketQuery(ctx, "idx-a", "", ListQuery{
				Q:     fbQ,
				Sort:  SortSource,
				Desc:  false,
				Limit: 50,
			}, 51)
			if err != nil {
				t.Fatalf("buildSourceBucketQuery(q=%q): %v", fbQ, err)
			}
			srcPlan := explainListPlanWithSeqScan(t, ctx, db, true, srcSQL, srcArgs...)
			if strings.Contains(srcPlan, "vault_releases_fts") || strings.Contains(srcPlan, "VIRTUAL TABLE") {
				t.Fatalf("fallback q=%q sort=source unexpectedly used FTS5: %s", fbQ, srcPlan)
			}
			assertListPlan(t, false, fmt.Sprintf("fallback q=%q sort=source", fbQ), srcPlan, "vault_list_source", true)
		}

		// Selectivity probe decisions must be cached per probe term across queries.
		lib.ftsProbeMu.Lock()
		entRare, okRare := lib.ftsProbe["zxqneedle"]
		entCommon, okCommon := lib.ftsProbe["1080p"]
		lib.ftsProbeMu.Unlock()
		if !okRare || !entRare.selective {
			t.Fatalf("ftsProbe[zxqneedle] = (%+v, %v), want selective=true", entRare, okRare)
		}
		if !okCommon || entCommon.selective {
			t.Fatalf("ftsProbe[1080p] = (%+v, %v), want selective=false", entCommon, okCommon)
		}
	}

	// 3. Functional correctness across 3+ char, short (<3 char), Unicode, literal wildcard, and paginated searches.
	cases := []struct {
		q    string
		want []string
	}{
		{"zxqneedle", []string{"ZxqNeedle.Alpha.2025", "ZxqNeedle.Beta.2024"}},
		{"ZXQNEEDLE", []string{"ZxqNeedle.Alpha.2025", "ZxqNeedle.Beta.2024"}},
		{"éclair", []string{"Éclair.Rare_Tag.2025"}},
		{"eclair", []string{"Éclair.Rare_Tag.2025"}},
		{"rare_tag", []string{"Éclair.Rare_Tag.2025"}},
		{"rarextag", nil},
		{"h_1080p", nil},
		{"100%", []string{"Q9.Short_Hit.100%.2025"}},
		{"q9", []string{"Q9.Short_Hit.100%.2025"}},
		{"война", []string{"ВОЙНА.Rare.2025"}},
		{"ωμέγα", []string{"Ωμέγα.Rare.2025"}},
		{"ωμεγα", []string{"Ωμέγα.Rare.2025"}},
	}
	for _, tc := range cases {
		res, err := pl.ListPage(ctx, ListQuery{Q: tc.q, Sort: SortName, Desc: false, Limit: 20})
		if err != nil {
			t.Fatalf("ListPage(q=%q): %v", tc.q, err)
		}
		var got []string
		for _, e := range res.Entries {
			got = append(got, e.Name)
		}
		if !slices.Equal(got, tc.want) {
			t.Fatalf("ListPage(q=%q) = %v, want %v", tc.q, got, tc.want)
		}
		legacy, err := lister.List(ctx, tc.q, "", nil, 20, "")
		if err != nil {
			t.Fatalf("List(q=%q): %v", tc.q, err)
		}
		if len(legacy) != len(tc.want) {
			t.Fatalf("List(q=%q) returned %d rows, want %d", tc.q, len(legacy), len(tc.want))
		}
	}

	// Paginate 2 matches with Limit=1 to verify cursor seeking combined with trigram search.
	page1, err := pl.ListPage(ctx, ListQuery{Q: "zxqneedle", Sort: SortName, Desc: false, Limit: 1})
	if err != nil || len(page1.Entries) != 1 || page1.Entries[0].Name != "ZxqNeedle.Alpha.2025" || page1.NextCursor == "" {
		t.Fatalf("paginated trigram page1 = (%+v, %v)", page1, err)
	}
	page2, err := pl.ListPage(ctx, ListQuery{Q: "zxqneedle", Sort: SortName, Desc: false, Limit: 1, Cursor: page1.NextCursor})
	if err != nil || len(page2.Entries) != 1 || page2.Entries[0].Name != "ZxqNeedle.Beta.2024" || page2.NextCursor != "" {
		t.Fatalf("paginated trigram page2 = (%+v, %v)", page2, err)
	}

	// Paginate SortSource across multiple source buckets (display names invert raw IDs):
	// both selective FTS single-shot path and common-term bucket-walk fallback.
	srcNames := map[string]string{"idx-b": "Indexer A", "idx-a": "Indexer B"}
	for _, tc := range []struct {
		desc  bool
		first string
		last  string
	}{
		{false, "ZxqNeedle.Beta.2024", "ZxqNeedle.Alpha.2025"},
		{true, "ZxqNeedle.Alpha.2025", "ZxqNeedle.Beta.2024"},
	} {
		sp1, err := pl.ListPage(ctx, ListQuery{Q: "zxqneedle", Sort: SortSource, Desc: tc.desc, Limit: 1, SourceNames: srcNames})
		if err != nil || len(sp1.Entries) != 1 || sp1.Entries[0].Name != tc.first || sp1.NextCursor == "" {
			t.Fatalf("SortSource selective desc=%v page1 = (%+v, %v), want %s", tc.desc, sp1, err, tc.first)
		}
		sp2, err := pl.ListPage(ctx, ListQuery{Q: "zxqneedle", Sort: SortSource, Desc: tc.desc, Limit: 1, Cursor: sp1.NextCursor, SourceNames: srcNames})
		if err != nil || len(sp2.Entries) != 1 || sp2.Entries[0].Name != tc.last || sp2.NextCursor != "" {
			t.Fatalf("SortSource selective desc=%v page2 = (%+v, %v), want %s", tc.desc, sp2, err, tc.last)
		}
	}
	commonP1, err := pl.ListPage(ctx, ListQuery{Q: "1080p", Sort: SortSource, Desc: false, Limit: 25, SourceNames: srcNames})
	if err != nil || len(commonP1.Entries) != 25 || commonP1.NextCursor == "" {
		t.Fatalf("SortSource common page1 = (len=%d next=%q err=%v)", len(commonP1.Entries), commonP1.NextCursor, err)
	}
	commonP2, err := pl.ListPage(ctx, ListQuery{Q: "1080p", Sort: SortSource, Desc: false, Limit: 25, Cursor: commonP1.NextCursor, SourceNames: srcNames})
	if err != nil || len(commonP2.Entries) != 25 || commonP2.NextCursor == "" {
		t.Fatalf("SortSource common page2 = (len=%d next=%q err=%v)", len(commonP2.Entries), commonP2.NextCursor, err)
	}
	if commonP1.Entries[0].Source != "idx-b" || commonP2.Entries[0].Source != "idx-b" || commonP2.Entries[0].Key <= commonP1.Entries[24].Key {
		t.Fatalf("SortSource common pagination order invalid: p1_last=(%s,%s) p2_first=(%s,%s)",
			commonP1.Entries[24].Source, commonP1.Entries[24].Key, commonP2.Entries[0].Source, commonP2.Entries[0].Key)
	}
	noMatchSrc, err := pl.ListPage(ctx, ListQuery{Q: "h_1080p", Sort: SortSource, Desc: false, Limit: 10, SourceNames: srcNames})
	if err != nil || len(noMatchSrc.Entries) != 0 || noMatchSrc.NextCursor != "" {
		t.Fatalf("SortSource non-selective wildcard h_1080p = (%+v, %v), want empty", noMatchSrc, err)
	}

	// 4. Verify PostgreSQL fallback when vault_list_name_trgm is absent (e.g. server without pg_trgm).
	if isPG && pgHasTrgm {
		dropTx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := dropTx.ExecContext(ctx, `DROP INDEX vault_list_name_trgm`); err != nil {
			dropTx.Rollback()
			t.Fatal(err)
		}
		query, args, _, _, err := lib.buildListPageQuery(ctx, ListQuery{Q: "zxqneedle", Sort: SortName, Desc: false, Limit: 10})
		if err != nil {
			dropTx.Rollback()
			t.Fatal(err)
		}
		rows, err := dropTx.QueryContext(ctx, query, args...)
		if err != nil {
			dropTx.Rollback()
			t.Fatalf("pg fallback query without vault_list_name_trgm: %v", err)
		}
		var names []string
		for rows.Next() {
			row, err := scanPageRow(rows)
			if err != nil {
				rows.Close()
				dropTx.Rollback()
				t.Fatal(err)
			}
			names = append(names, row.entry.Name)
		}
		rows.Close()
		dropTx.Rollback()
		want := []string{"ZxqNeedle.Alpha.2025", "ZxqNeedle.Beta.2024"}
		if !slices.Equal(names, want) {
			t.Fatalf("pg fallback without trigram index = %v, want %v", names, want)
		}
	}

	// 5. Verify UPDATE trigger keeps FTS5 / GIN in sync on OwnerMatch rename, cache invalidates, plus SQLite FTS5 integrity-check.
	genBefore := lib.ftsGen.Load()
	doc := strings.Replace(fixture, "aa@a", "zxq1@a", 1)
	if _, err := s.Put(ctx, PutRequest{
		NZB:        []byte(doc),
		Source:     "idx-a",
		OwnerMatch: true,
		Release:    core.Release{ID: "rel-zxq1", IndexerID: "idx-a", Name: "ZxqRenamed.Alpha.2025", Size: 2048},
	}); err != nil {
		t.Fatalf("rename Put: %v", err)
	}
	if lib.ftsGen.Load() <= genBefore {
		t.Fatalf("ftsGen did not advance after Put: before=%d after=%d", genBefore, lib.ftsGen.Load())
	}
	resOld, err := pl.ListPage(ctx, ListQuery{Q: "zxqneedle", Sort: SortName, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(resOld.Entries) != 1 || resOld.Entries[0].Key != targetKeys["zxq2"] {
		t.Fatalf("after rename, q=zxqneedle returned %+v, want only zxq2", resOld.Entries)
	}
	resNew, err := pl.ListPage(ctx, ListQuery{Q: "zxqrenamed", Sort: SortName, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(resNew.Entries) != 1 || resNew.Entries[0].Key != targetKeys["zxq1"] {
		t.Fatalf("after rename, q=zxqrenamed returned %+v, want zxq1", resNew.Entries)
	}
	if !isPG {
		if _, err := db.ExecContext(ctx, `INSERT INTO vault_releases_fts(vault_releases_fts) VALUES('integrity-check')`); err != nil {
			t.Fatalf("vault_releases_fts integrity-check failed: %v", err)
		}
	}
}
