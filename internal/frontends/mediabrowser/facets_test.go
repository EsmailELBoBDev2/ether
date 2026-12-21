package mediabrowser

import (
	"context"
	"errors"
	"github.com/braedonsaunders/ether/internal/conform/openapi/spectest"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/frontend/frontendtest"
	"github.com/braedonsaunders/ether/internal/frontend/kit/ids"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestFacetsAndPolicyScopedFilterResolution(t *testing.T) {
	v := &frontend.Viewer{ID: 1}
	facet := core.FacetValue{ID: "12345678901234567890123456789012", Key: "Drama", Title: "Drama"}
	filtered := false
	exp := frontendtest.Experience{FacetsFunc: func(_ context.Context, user *core.Viewer, _ core.Device, view, kind string) ([]core.FacetValue, error) {
		if user != v || view != "1" || kind != "genre" {
			t.Fatal(user, view, kind)
		}
		return []core.FacetValue{facet}, nil
	}, ResolveFacetFunc: func(_ context.Context, user *core.Viewer, _ core.Device, view, kind, id string) (core.FacetValue, error) {
		if user != v || view != "1" || kind != "genre" || id != facet.ID {
			return core.FacetValue{}, errors.New("denied")
		}
		return facet, nil
	}, LibraryItemsFunc: func(_ context.Context, _ *core.Viewer, _ core.Device, _ string, q frontend.ItemQuery) (core.Page, error) {
		filtered = len(q.Filter.Genres) == 1 && q.Filter.Genres[0] == "Drama"
		return core.Page{}, nil
	}}
	ident := frontendtest.Identity{ResolveFunc: func(context.Context, string) (*frontend.Viewer, error) { return v, nil }}
	inst, err := (Jellyfin{MachineID: "test"}).Mount(context.Background(), frontend.Host{Identity: ident, Experience: exp})
	if err != nil {
		t.Fatal(err)
	}
	view, _ := ids.GUID(ids.View, 1)
	call := func(path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("GET", path, nil)
		r.Header.Set("X-Emby-Token", "grant")
		inst.Handler().ServeHTTP(w, r)
		return w
	}
	path := "/Genres?ParentId=" + view
	w := call(path)
	if w.Code != 200 || !strings.Contains(w.Body.String(), facet.ID) {
		t.Fatal(w.Code, w.Body.String())
	}
	if doc := spectest.Document(t, "jellyfin"); doc != nil {
		if e := doc.Validate("GET", path, w.Code, w.Header().Get("Content-Type"), w.Body.Bytes()); e != nil {
			t.Fatal(e)
		}
	}
	w = call("/Items?ParentId=" + view + "&GenreIds=" + facet.ID)
	if w.Code != 200 || !filtered {
		t.Fatal(w.Code, w.Body.String())
	}
	w = call("/Items?ParentId=" + view + "&GenreIds=forbidden")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"TotalRecordCount":0`) {
		t.Fatal(w.Code, w.Body.String())
	}
}

// Jellyfin Web reads the item behind a studio or genre link (list.js) before
// it lists that studio's or genre's titles; a 404 there leaves the page
// loading forever.
func TestJellyfinItemDetailResolvesStudioAndGenreIDs(t *testing.T) {
	v := &frontend.Viewer{ID: 1}
	studio := core.FacetValue{ID: "4c4bf462e20352a1a22344ca3a3b0130", Key: "Good One", Title: "Good One"}
	genre := core.FacetValue{ID: "ac732cab15835edc850023ef63f18bbf", Key: "Comedy", Title: "Comedy"}
	exp := frontendtest.Experience{ResolveFacetFunc: func(_ context.Context, user *core.Viewer, _ core.Device, view, kind, id string) (core.FacetValue, error) {
		if user != v || view != "" {
			t.Fatal(user, view)
		}
		switch {
		case kind == "studio" && id == studio.ID:
			return studio, nil
		case kind == "genre" && id == genre.ID:
			return genre, nil
		}
		return core.FacetValue{}, core.ErrNotFound
	}}
	ident := frontendtest.Identity{ResolveFunc: func(context.Context, string) (*frontend.Viewer, error) { return v, nil }}
	inst, err := (Jellyfin{MachineID: "test"}).Mount(context.Background(), frontend.Host{Identity: ident, Experience: exp})
	if err != nil {
		t.Fatal(err)
	}
	call := func(path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("GET", path, nil)
		r.Header.Set("X-Emby-Token", "grant")
		inst.Handler().ServeHTTP(w, r)
		return w
	}
	user, _ := ids.GUID(ids.User, 1)
	for _, c := range []struct{ id, typ, name string }{{studio.ID, "Studio", "Good One"}, {genre.ID, "Genre", "Comedy"}} {
		for _, path := range []string{"/Items/" + c.id, "/Users/" + user + "/Items/" + c.id} {
			w := call(path)
			body := w.Body.String()
			if w.Code != 200 || !strings.Contains(body, `"Type":"`+c.typ+`"`) || !strings.Contains(body, `"Name":"`+c.name+`"`) || !strings.Contains(body, `"Id":"`+c.id+`"`) {
				t.Fatal(path, w.Code, body)
			}
		}
	}
	if w := call("/Items/00000000000000000000000000000abc"); w.Code != 404 {
		t.Fatal(w.Code, w.Body.String())
	}
}
