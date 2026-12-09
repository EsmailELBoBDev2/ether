package mediabrowser

import (
	"context"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/frontend/frontendtest"
	"github.com/braedonsaunders/ether/internal/frontend/kit/ids"
)

// refillCountingEditions records detail-page search refills.
type refillCountingEditions struct {
	variantEditions
	refills atomic.Int32
}

func (e *refillCountingEditions) RefillSearchCache(*frontend.Title) <-chan struct{} {
	e.refills.Add(1)
	return nil
}

// A detail page whose versions are configured slots lists them without the
// release search, but a picked slot plays from it: opening the page starts
// that search, as on Plex. Local editions never search.
func TestSlotDetailPageStartsReleaseSearch(t *testing.T) {
	for _, tc := range []struct {
		name    string
		version string
		client  string
		want    int32
	}{
		{"configured slots", languageVersionSelector("english"), "slot-refill-device", 1},
		{"local edition", "local-edition-1", "edition-refill-device", 0},
	} {
		editions := &refillCountingEditions{}
		detail := frontend.ItemDetail{
			Title:    frontend.Title{Key: 5, Type: "movie", Title: "Movie"},
			Versions: []frontend.Version{{ID: tc.version, Name: "Version"}},
		}
		viewer := &frontend.Viewer{ID: 1}
		inst, err := Jellyfin{MachineID: "test"}.Mount(context.Background(), frontend.Host{
			Identity: frontendtest.Identity{ResolveFunc: func(context.Context, string) (*frontend.Viewer, error) { return viewer, nil }},
			Experience: frontendtest.Experience{ItemFunc: func(context.Context, frontend.ItemRequest) (frontend.ItemDetail, error) {
				return detail, nil
			}},
			Sessions:       frontendtest.Sessions{},
			Capabilities:   frontendtest.Capabilities{},
			Editions:       editions,
			VersionHandles: newVariantHandles(5),
		})
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest("GET", "/Items/"+ids.RatingKeyGUID(5), nil)
		r.Header.Set("X-Emby-Token", "grant")
		r.Header.Set("X-Emby-Authorization", `MediaBrowser Client="Jellyfin Web", Device="Chrome", DeviceId="`+tc.client+`", Version="10.10.7"`)
		w := httptest.NewRecorder()
		inst.Handler().ServeHTTP(w, r)
		if w.Code != 200 {
			t.Fatalf("%s: %d %s", tc.name, w.Code, w.Body.String())
		}
		if got := editions.refills.Load(); got != tc.want {
			t.Fatalf("%s: refills = %d, want %d", tc.name, got, tc.want)
		}
	}
}
