package catalog

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestTierPinnedIndexesCoverIndexedBy: every catalog_titles index a query
// pins goes through c.indexedBy (which the tier swap turns off while it
// rebuilds them) and is in tierPinnedIndexes, rebuilt first.
// A tier migration that an earlier release began goes on with the indexes of
// this one: without those retired since, and with those built since.
func TestTierMigrationKeepsToThisReleasesIndexes(t *testing.T) {
	c := admissionCatalog(t)
	ctx := t.Context()
	if err := c.setMeta(ctx, tierMetaIndex, `[{"Name":"catalog_titles_type_status","SQL":"CREATE INDEX catalog_titles_type_status ON catalog_titles(type,status)"},
		{"Name":"catalog_titles_sort","SQL":"CREATE INDEX catalog_titles_sort ON catalog_titles(sort_title)"}]`); err != nil {
		t.Fatal(err)
	}
	defs, err := c.tierIndexDefs(ctx)
	if err != nil || len(defs) != 1 || defs[0].Name != "catalog_titles_sort" {
		t.Fatalf("the list goes on with %+v, %v", defs, err)
	}
	if _, err := c.db.ExecContext(ctx, `DROP INDEX `+titleChildrenIndex+`; CREATE INDEX `+tierTempIndex+`catalog_titles_type_status ON catalog_titles(type,status)`); err != nil {
		t.Fatal(err)
	}
	if err := c.tierMissingIndexes(ctx); err != nil {
		t.Fatal(err)
	}
	var built, left int
	if err := c.db.QueryRowContext(ctx, `SELECT COUNT(*) FILTER (WHERE name=?), COUNT(*) FILTER (WHERE name LIKE '%type_status') FROM sqlite_schema`, titleChildrenIndex).Scan(&built, &left); err != nil || built != 1 || left != 0 {
		t.Fatalf("built %d, retired left %d, %v", built, left, err)
	}
}

func TestTierPinnedIndexesCoverIndexedBy(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	direct := regexp.MustCompile(`(?m)^[^/]*INDEXED BY ([a-z0-9_]+)`)
	helper := regexp.MustCompile(`(?:indexedBy|indexHint)\("([a-z0-9_]+)"\)`)
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, re := range []*regexp.Regexp{direct, helper} {
			for _, m := range re.FindAllStringSubmatch(string(src), -1) {
				if re == direct && f != "tier_swap.go" {
					t.Errorf("%s pins %s with a literal INDEXED BY; use c.indexedBy so the tier swap can unpin it", f, m[1])
				}
				if strings.HasPrefix(m[1], "catalog_titles") && !tierPinnedIndexes[m[1]] {
					t.Errorf("%s names catalog_titles index %s in INDEXED BY; add it to tierPinnedIndexes", f, m[1])
				}
			}
		}
	}
	if !tierPinnedIndexes[keysetIndex] {
		t.Errorf("keysetIndex %s is not pinned", keysetIndex)
	}
}
