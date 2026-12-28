package mediabrowser

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"testing"

	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/frontend/frontendtest"
)

// The Jellyfin Android TV screen saver asks /Items for random Movie and
// Series titles with a backdrop, an age as a number in maxOfficialRating,
// and hasParentalRating when its age rule requires a rating at all
// (DreamViewModel.getRandomLibraryShowcaseItems). Titles it cannot use
// are skipped without a pause, so an answer full of them makes it ask
// again at once, for ever; an empty answer rests it.
func TestItemQueryOfficialRatingFilters(t *testing.T) {
	for _, tc := range []struct {
		name  string
		query url.Values
		want  frontend.Filter
	}{
		{
			name:  "screen saver's age as a number",
			query: url.Values{"MaxOfficialRating": {"13"}, "HasParentalRating": {"true"}},
			want:  frontend.Filter{MaxContentRating: "PG-13", MinContentRating: "G"},
		},
		{
			name:  "rating labels",
			query: url.Values{"MaxOfficialRating": {"PG"}, "MinOfficialRating": {"TV-G"}},
			want:  frontend.Filter{MaxContentRating: "PG", MinContentRating: "G"},
		},
		{
			name:  "min age as a number",
			query: url.Values{"MinOfficialRating": {"16"}},
			want:  frontend.Filter{MinContentRating: "R"},
		},
		{
			name:  "only unrated",
			query: url.Values{"HasParentalRating": {"false"}},
			want:  frontend.Filter{ContentRatings: []string{"NR"}},
		},
		{
			name:  "has official rating",
			query: url.Values{"HasOfficialRating": {"true"}},
			want:  frontend.Filter{MinContentRating: "G"},
		},
		{
			name:  "a stricter min wins over hasParentalRating",
			query: url.Values{"MinOfficialRating": {"13"}, "HasParentalRating": {"true"}},
			want:  frontend.Filter{MinContentRating: "PG-13"},
		},
		{
			name:  "a value naming no rating is no filter, as in Jellyfin",
			query: url.Values{"MaxOfficialRating": {"banana"}},
			want:  frontend.Filter{},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/Items?"+tc.query.Encode(), nil)
			if got := itemQuery(r).Filter; !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("Items filter = %+v, want %+v", got, tc.want)
			}
		})
	}
}

// The screen saver's whole request reaches the catalogue query, so the
// total it is told and every page after the first are already filtered.
func TestScreensaverQueryReachesLibraryItems(t *testing.T) {
	var got []frontend.ItemQuery
	exp := frontendtest.Experience{LibraryItemsFunc: func(_ context.Context, _ *frontend.Viewer, _ frontend.Device, _ string, q frontend.ItemQuery) (frontend.Page, error) {
		got = append(got, q)
		return frontend.Page{Items: []frontend.Title{}, Total: 0}, nil
	}}
	ident := frontendtest.Identity{ResolveFunc: func(context.Context, string) (*frontend.Viewer, error) {
		return &frontend.Viewer{ID: 2}, nil
	}}
	inst, err := (Jellyfin{MachineID: "test"}).Mount(context.Background(), frontend.Host{Identity: ident, Experience: exp})
	if err != nil {
		t.Fatal(err)
	}
	for _, start := range []string{"0", "25"} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("GET", "/Items?IncludeItemTypes=Movie,Series&Recursive=true&SortBy=Random&Limit=25&StartIndex="+start+"&ImageTypes=Backdrop&MaxOfficialRating=13&HasParentalRating=true", nil)
		r.Header.Set("X-Emby-Token", "grant")
		inst.Handler().ServeHTTP(w, r)
		if w.Code != 200 {
			t.Fatalf("StartIndex=%s: %d %s", start, w.Code, w.Body.String())
		}
	}
	if len(got) != 2 {
		t.Fatalf("LibraryItems calls = %d, want 2", len(got))
	}
	for n, q := range got {
		if q.Filter.MaxContentRating != "PG-13" || q.Filter.MinContentRating != "G" {
			t.Errorf("page %d filter = %+v, want max PG-13 and a rating required", n, q.Filter)
		}
		if !reflect.DeepEqual(q.Filter.RequireImages, []string{"backdrop"}) {
			t.Errorf("page %d RequireImages = %v, want [backdrop]", n, q.Filter.RequireImages)
		}
	}
}

func TestItemQueryImageTypes(t *testing.T) {
	for _, tc := range []struct {
		name  string
		query string
		want  []string
		empty bool
	}{
		{"backdrop only", "ImageTypes=Backdrop", []string{"backdrop"}, false},
		{"several kinds any-of", "ImageTypes=Primary,Backdrop,Logo", []string{"backdrop", "logo", "poster"}, false},
		{"pipe-delimited", "ImageTypes=Primary|Logo", []string{"logo", "poster"}, false},
		{"known beside unpromised", "ImageTypes=Thumb,Backdrop", []string{"backdrop"}, false},
		{"only kinds no row shows", "ImageTypes=Thumb,Banner", nil, true},
		{"unknown word ignored", "ImageTypes=Banana", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/Items?"+tc.query, nil)
			q := itemQuery(r)
			if !reflect.DeepEqual(q.Filter.RequireImages, tc.want) {
				t.Fatalf("RequireImages = %v, want %v", q.Filter.RequireImages, tc.want)
			}
			if empty := q.Filter.IncludeKeys != nil && len(q.Filter.IncludeKeys) == 0; empty != tc.empty {
				t.Fatalf("empty result = %v, want %v (IncludeKeys %v)", empty, tc.empty, q.Filter.IncludeKeys)
			}
		})
	}
}
