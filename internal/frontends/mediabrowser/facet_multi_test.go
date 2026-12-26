package mediabrowser

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/braedonsaunders/ether/internal/frontend"
)

// Two studios narrow to the titles of either, by ID or by name.
func TestMultipleStudiosMatchEither(t *testing.T) {
	resolve := func(_, id string) (frontend.FacetValue, error) { return frontend.FacetValue{Key: id}, nil }
	for query, want := range map[string][]string{
		"StudioIds=Northlight%7CSunbeam":        {"Northlight", "Sunbeam"},
		"StudioIds=Northlight,Sunbeam":          {"Northlight", "Sunbeam"},
		"Studios=Northlight%7CSunbeam":          {"Northlight", "Sunbeam"},
		"Studios=Northlight&Studios=Sunbeam":    {"Northlight", "Sunbeam"},
		"StudioIds=Northlight,Northlight":       {"Northlight"},
		"Studios=Warner+Bros.%2C+Inc.":          {"Warner Bros., Inc."},
		"Studios=Northlight&StudioIds=resolved": {"Northlight"},
	} {
		r := httptest.NewRequest(http.MethodGet, "/Items?"+query, nil)
		q := itemQuery(r)
		if err := (&instance{}).resolveItemFacetFilters(r, &q, false, resolve); err != nil {
			t.Fatal(query, err)
		}
		if len(want) == 1 {
			if q.Filter.Studio != want[0] || len(q.Filter.Studios) != 0 {
				t.Fatalf("%s: studio %q, studios %q", query, q.Filter.Studio, q.Filter.Studios)
			}
		} else if q.Filter.Studio != "" || !slices.Equal(q.Filter.Studios, want) {
			t.Fatalf("%s: studio %q, studios %q", query, q.Filter.Studio, q.Filter.Studios)
		}
	}
}
