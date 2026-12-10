package mediabrowser

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/conform/openapi/spectest"
	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/frontend/frontendtest"
	"github.com/braedonsaunders/ether/internal/frontend/kit/ids"
)

func TestMediaSegments(t *testing.T) {
	ident := frontendtest.Identity{ResolveFunc: func(context.Context, string) (*frontend.Viewer, error) { return &frontend.Viewer{ID: 1}, nil }}
	exp := frontendtest.Experience{ItemFunc: func(_ context.Context, r frontend.ItemRequest) (frontend.ItemDetail, error) {
		return frontend.ItemDetail{Markers: []frontend.Marker{{Type: "intro", Start: time.Second, End: 2 * time.Second}, {Type: "credits", Start: 3 * time.Second, End: 4 * time.Second}}}, nil
	}}
	inst, err := (Jellyfin{MachineID: "test"}).Mount(context.Background(), frontend.Host{Identity: ident, Experience: exp})
	if err != nil {
		t.Fatal(err)
	}
	path := "/MediaSegments/" + ids.RatingKeyGUID(5) + "?includeSegmentTypes=Intro"
	w := httptest.NewRecorder()
	r := httptest.NewRequest("GET", path, nil)
	r.Header.Set("X-Emby-Token", "grant")
	inst.Handler().ServeHTTP(w, r)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"Type":"Intro"`) || strings.Contains(w.Body.String(), `"Type":"Outro"`) {
		t.Fatal(w.Code, w.Body.String())
	}
	doc := spectest.Document(t, "jellyfin")
	if doc == nil {
		return
	}
	if err := doc.Validate("GET", path, w.Code, w.Header().Get("Content-Type"), w.Body.Bytes()); err != nil {
		t.Fatal(err)
	}
}

func TestRokuMediaSegmentDiscovery(t *testing.T) {
	ident := frontendtest.Identity{ResolveFunc: func(context.Context, string) (*frontend.Viewer, error) {
		return &frontend.Viewer{ID: 1}, nil
	}}
	exp := frontendtest.Experience{ItemFunc: func(_ context.Context, req frontend.ItemRequest) (frontend.ItemDetail, error) {
		markers := []frontend.Marker{{Type: "intro", Start: 25 * time.Second, End: 55 * time.Second}}
		if req.Key == 5 {
			markers = append(markers, frontend.Marker{Type: "credits", Start: 20 * time.Minute, End: 21 * time.Minute})
		} else {
			markers[0].End = markers[0].Start
		}
		return frontend.ItemDetail{Title: frontend.Title{Key: req.Key, Type: "episode"}, Markers: markers}, nil
	}}
	inst, err := (Jellyfin{MachineID: "test"}).Mount(context.Background(), frontend.Host{Identity: ident, Experience: exp})
	if err != nil {
		t.Fatal(err)
	}
	userID, _ := ids.GUID(ids.User, 1)
	for _, key := range []frontend.RatingKey{5, 6} {
		id := ids.RatingKeyGUID(key)
		code, body := rokuGet(t, inst, "/Items/"+id+"?userid="+userID+"&fields=Chapters,Trickplay")
		if code != 200 {
			t.Fatalf("item detail: %d %s", code, body)
		}
		sources, _ := rokuJSON(t, body)["MediaSources"].([]any)
		if len(sources) == 0 || sources[0].(map[string]any)["HasSegments"] != (key == 5) {
			t.Fatalf("unexpected source flags for %s: %v", id, sources)
		}
	}
	id := ids.RatingKeyGUID(5)
	code, body := rokuGet(t, inst, "/mediasegments/"+id)
	if code != 200 {
		t.Fatalf("segments: %d %s", code, body)
	}
	reply := rokuJSON(t, body)
	items, _ := reply["Items"].([]any)
	if reply["TotalRecordCount"] != float64(2) || reply["StartIndex"] != float64(0) || len(items) != 2 {
		t.Fatalf("unexpected segment list: %s", body)
	}
	for n, want := range []struct {
		kind       string
		start, end float64
	}{
		{"Intro", 250000000, 550000000},
		{"Outro", 12000000000, 12600000000},
	} {
		item := items[n].(map[string]any)
		if item["ItemId"] != id || item["Type"] != want.kind || item["StartTicks"] != want.start || item["EndTicks"] != want.end {
			t.Fatalf("unexpected %s segment: %v", want.kind, item)
		}
	}
}
