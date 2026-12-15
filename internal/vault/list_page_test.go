package vault

import (
	"fmt"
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
	kEclair := putNZB("eclair", "Éclair.2025", "idx-deleted", 2000, base.Add(2*time.Hour), base.Add(20*time.Hour), 2, HealthUnknown)
	kUpload := putNZB("upload", "charlie.2023", "owner:upload", 5000, base.Add(3*time.Hour), base.Add(5*time.Hour), 9, HealthOK)
	kImport := putNZB("import", "Delta.2022", "import:folder", 4000, base.Add(5*time.Hour), base.Add(15*time.Hour), 1, HealthUnknown)
	kLegacy := putNZB("legacy", "echo.2021", LegacyAliasIndexer, 1000, base.Add(6*time.Hour), base.Add(2*time.Hour), 4, HealthOK)
	kBlank := putTorrent("fedcba9876543210fedcba9876543210fedcba98", "Foxtrot.2020", "", 6000, base.Add(7*time.Hour), base.Add(1*time.Hour), 0, HealthDead)

	allKeys := []Key{kAlpha, kBeta, kEclair, kUpload, kImport, kLegacy, kBlank}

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

	// Default empty sort uses SortLastUsed; verify most-recent-first when Desc=true.
	gotDefault := collectPages(ListQuery{Desc: true, Limit: 3})
	if len(gotDefault) != len(allKeys) {
		t.Fatalf("default sort returned %d entries, want %d", len(gotDefault), len(allKeys))
	}
	if gotDefault[0].LastUsed.Unix() != base.Add(20*time.Hour).Unix() || gotDefault[len(gotDefault)-1].Key != kBlank {
		t.Fatalf("default sort order wrong: first=%s (%v), last=%s (%v)",
			gotDefault[0].Name, gotDefault[0].LastUsed, gotDefault[len(gotDefault)-1].Name, gotDefault[len(gotDefault)-1].LastUsed)
	}

	// SortSource asc puts "" < "imported" < "indexer a" < "indexer b" < "legacy cache" < "removed indexer" < "uploaded".
	gotSrcAsc := collectPages(ListQuery{Sort: SortSource, Desc: false, Limit: 2, SourceNames: sourceNames})
	wantSrcOrder := []Key{kBlank, kImport, kBeta, kAlpha, kLegacy, kEclair, kUpload}
	for i, want := range wantSrcOrder {
		if gotSrcAsc[i].Key != want {
			t.Fatalf("SortSource asc[%d] = %s (source=%q), want %s", i, gotSrcAsc[i].Key, gotSrcAsc[i].Source, want)
		}
	}

	// Filtering combined with sort and pagination.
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
		cmp = strings.Compare(asciiLower(a.Name), asciiLower(b.Name))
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

func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + ('a' - 'A')
		}
	}
	return string(b)
}

func TestListPageUsesIndexesWithoutTempSort(t *testing.T) {
	ctx := t.Context()
	db := store.OpenTest(t)
	s, err := Open(ctx, Options{Dir: t.TempDir(), DB: db})
	if err != nil {
		t.Fatal(err)
	}
	lib := s.(*library)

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

	for _, tc := range indexedSorts {
		for _, desc := range []bool{true, false} {
			query, args, _, _, err := lib.buildListPageQuery(ListQuery{
				Sort:  tc.sort,
				Desc:  desc,
				Limit: 50,
			})
			if err != nil {
				t.Fatalf("buildListPageQuery(%s, %v): %v", tc.sort, desc, err)
			}
			rows, err := db.QueryContext(ctx, "EXPLAIN QUERY PLAN "+query, args...)
			if err != nil {
				t.Fatalf("EXPLAIN(%s, %v): %v", tc.sort, desc, err)
			}
			var details []string
			for rows.Next() {
				var id, parent, notused int
				var detail string
				if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
					t.Fatal(err)
				}
				details = append(details, detail)
			}
			rows.Close()
			plan := strings.Join(details, " | ")
			if strings.Contains(plan, "TEMP B-TREE") {
				t.Fatalf("sort=%s desc=%v used temp sort: %s", tc.sort, desc, plan)
			}
			if !strings.Contains(plan, tc.index) {
				t.Fatalf("sort=%s desc=%v did not use index %s: %s", tc.sort, desc, tc.index, plan)
			}
		}
	}
}
