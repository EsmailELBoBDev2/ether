package experience

import (
	"slices"
	"testing"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend"
)

// Jellyfin Web's studio page asks for every recursive item with no type. In a
// show library that expanded each matching series into its seasons and
// episodes and ran past the deadline; it lists the series instead.
func TestFacetListingNarrowsToTitles(t *testing.T) {
	studio := frontend.ItemQuery{MediaBrowserTypes: true, Recursive: true, Filter: core.Filter{Studios: []string{"netflix"}}}
	if typ, ok := facetListingTypes(core.TypeShow, facetListingRequest(studio)); !ok || !slices.Equal(typ, []core.MediaType{core.TypeShow}) {
		t.Fatalf("show library = %v %v", typ, ok)
	}
	if typ, ok := facetListingTypes("", facetListingRequest(studio)); !ok || !slices.Equal(typ, []core.MediaType{core.TypeMovie, core.TypeShow}) {
		t.Fatalf("mixed library = %v %v", typ, ok)
	}
	if _, ok := facetListingTypes(core.TypeMovie, facetListingRequest(studio)); ok {
		t.Fatal("a movie library has nothing to expand")
	}
	for name, q := range map[string]frontend.ItemQuery{
		"typed":         {MediaBrowserTypes: true, Recursive: true, Types: []core.MediaType{core.TypeEpisode}, Filter: studio.Filter},
		"not recursive": {MediaBrowserTypes: true, Filter: studio.Filter},
		"no facet":      {MediaBrowserTypes: true, Recursive: true},
		"person":        {MediaBrowserTypes: true, Recursive: true, Filter: core.Filter{Person: 7}},
		"plex":          {Recursive: true, Filter: studio.Filter},
	} {
		if facetListingRequest(q) {
			t.Fatalf("%s: narrowed", name)
		}
	}
}
