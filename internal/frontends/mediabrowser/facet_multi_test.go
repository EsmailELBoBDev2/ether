package mediabrowser

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"testing"

	"github.com/braedonsaunders/ether/internal/frontend"
)

// Jellyfin ORs StudioIds and PersonIds: two studios or two people narrow to
// either, instead of failing the request.
func TestMultipleStudiosAndPeopleMatchEither(t *testing.T) {
	resolve := func(kind, id string) (frontend.FacetValue, error) {
		return frontend.FacetValue{Key: id}, nil
	}
	r := httptest.NewRequest(http.MethodGet, "/Items?Studios=Northlight%7CWarner+Bros.%2C+Inc.&StudioIds=Northlight%7CSunbeam&PersonIds=287%7C301", nil)
	var q frontend.ItemQuery
	if err := (&instance{}).resolveItemFacetFilters(r, &q, false, resolve); err != nil {
		t.Fatal(err)
	}
	if q.Filter.Studio != "" || q.Filter.Group != nil || !slices.Equal(q.Filter.Studios, []string{"Northlight", "Warner Bros., Inc.", "Sunbeam"}) {
		t.Fatalf("studios: studio %q studios %+v", q.Filter.Studio, q.Filter.Studios)
	}
	if q.Filter.Person != 0 || len(q.Filter.Credits) != 1 || !slices.Equal(q.Filter.Credits[0].People, []int64{287, 301}) {
		t.Fatalf("people: person %d credits %+v", q.Filter.Person, q.Filter.Credits)
	}

	// One of each keeps the single-value filters.
	r = httptest.NewRequest(http.MethodGet, "/Items?StudioIds=Northlight&PersonIds=287", nil)
	q = frontend.ItemQuery{}
	if err := (&instance{}).resolveItemFacetFilters(r, &q, false, resolve); err != nil {
		t.Fatal(err)
	}
	if q.Filter.Studio != "Northlight" || q.Filter.Group != nil || q.Filter.Person != 287 || len(q.Filter.Credits) != 0 {
		t.Fatalf("single: %+v", q.Filter)
	}

	// Plugin libraries filter by one person only.
	plugin := strconv.FormatInt(frontend.PluginPersonID("Narrator"), 10)
	r = httptest.NewRequest(http.MethodGet, "/Items?PersonIds=287,"+plugin, nil)
	q = frontend.ItemQuery{}
	if err := (&instance{}).resolveItemFacetFilters(r, &q, false, resolve); err == nil {
		t.Fatal("two people including a plugin person were accepted")
	}
}

// Studios= by name: comma-joined or pipe-delimited names match any of them.
func TestStudiosByNameMatchAny(t *testing.T) {
	for _, raw := range []string{"Northlight,Sunbeam", "Northlight%7CSunbeam"} {
		q := itemQuery(httptest.NewRequest(http.MethodGet, "/Items?Studios="+raw, nil))
		if q.Filter.Studio != "" || q.Filter.Group != nil || !slices.Equal(q.Filter.Studios, []string{"Northlight", "Sunbeam"}) {
			t.Fatalf("Studios=%s: studio %q studios %+v", raw, q.Filter.Studio, q.Filter.Studios)
		}
	}
	if q := itemQuery(httptest.NewRequest(http.MethodGet, "/Items?Studios=Northlight", nil)); q.Filter.Studio != "Northlight" || q.Filter.Group != nil {
		t.Fatalf("one studio: %+v", q.Filter)
	}
}
