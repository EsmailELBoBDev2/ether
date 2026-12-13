package app

import (
	"context"
	"strings"
	"testing"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend"
)

func TestBoundTitleDetailCategories(t *testing.T) {
	in := make([]frontend.TitleDetailCategory, 20)
	for i := range in {
		in[i] = frontend.TitleDetailCategory{Name: " Cat ", Items: make([]frontend.TitleDetailItem, 30)}
		for j := range in[i].Items {
			in[i].Items[j].Text = strings.Repeat("x", 1500)
		}
	}
	in[0].Name = "  "
	out := boundTitleDetailCategories(in)
	if len(out) > 12 {
		t.Fatalf("categories = %d, want at most 12", len(out))
	}
	total := 0
	for _, c := range out {
		if c.Name != "Cat" {
			t.Fatalf("name not trimmed or blank kept: %q", c.Name)
		}
		for _, it := range c.Items {
			if n := len([]rune(it.Text)); n != 1200 {
				t.Fatalf("item length %d, want 1200", n)
			}
		}
		total += len(c.Items)
	}
	if total > 200 {
		t.Fatalf("items = %d, want at most 200", total)
	}
}

func TestSurfaceTitleDetailsSkipsWithoutPluginsOrIDs(t *testing.T) {
	v := &core.Viewer{}
	if got := (surfaceTitleDetails{}).TitleDetails(context.Background(), v, core.Title{Type: core.TypeMovie, IDs: core.IDs{TMDB: 550}}); got != nil {
		t.Fatalf("nil app returned %v", got)
	}
	if got := (surfaceTitleDetails{app: &App{}}).TitleDetails(context.Background(), v, core.Title{Type: core.TypeEpisode, IDs: core.IDs{TMDB: 550}}); got != nil {
		t.Fatalf("episode returned %v", got)
	}
}
