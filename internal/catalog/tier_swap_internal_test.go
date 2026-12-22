package catalog

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Every query pins an index through c.indexedBy, which resolves the name of a
// retired one and leaves out one that an upgrade has still to build.
func TestQueriesPinIndexesThroughIndexedBy(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	direct := regexp.MustCompile(`(?m)^[^/]*INDEXED BY ([a-z0-9_]+)`)
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range direct.FindAllStringSubmatch(string(src), -1) {
			t.Errorf("%s pins %s with a literal INDEXED BY; use c.indexedBy", f, m[1])
		}
	}
}
