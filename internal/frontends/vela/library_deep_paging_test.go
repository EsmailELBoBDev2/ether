package vela

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/frontend/frontendtest"
)

// A sorted listing is served by offset, and a cursor past offset 10,000 is
// refused as expired. The page that reaches that limit ends the listing
// instead of handing the app a cursor that fails the next request.
func TestVelaLibraryListingEndsAtTheOffsetLimit(t *testing.T) {
	views := []frontend.View{{ID: "1", Name: "Movies", Type: frontend.TypeMovie}}
	exp := frontendtest.Experience{
		ViewsFunc: func(context.Context, *frontend.Viewer) ([]frontend.View, error) { return views, nil },
		LibraryItemsFunc: func(_ context.Context, _ *frontend.Viewer, _ frontend.Device, _ string, q frontend.ItemQuery) (frontend.Page, error) {
			items := make([]frontend.Title, q.Limit)
			for n := range items {
				items[n] = frontend.Title{Key: core.MovieKey(int64(q.Offset + n + 1)), Title: "Movie"}
			}
			return frontend.Page{Items: items}, nil
		},
	}
	seal, err := encryption(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	i := &instance{seal: seal, host: frontend.Host{Identity: identityFake{}, Experience: exp}}
	request := func(target string) (int, object) {
		t.Helper()
		r := httptest.NewRequest("GET", target, nil)
		r.SetPathValue("id", "1")
		r.Header.Set("Authorization", "Bearer token")
		r.Header.Set("X-Vela-Device-Id", "device")
		w := httptest.NewRecorder()
		i.libraryItems(w, r)
		var out object
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(w.Code, w.Body.String(), err)
		}
		return w.Code, out
	}
	const list = "/vela/v0/libraries/1/items?limit=10&sort=rating"
	status, page := request(list)
	if status != 200 || page["continuation"] != "more" {
		t.Fatal(status, page)
	}
	// Move the app's cursor to just before the limit.
	b, err := base64.RawURLEncoding.DecodeString(page["nextCursor"].(string))
	if err != nil {
		t.Fatal(err)
	}
	b, err = i.seal.Open(nil, b[:i.seal.NonceSize()], b[i.seal.NonceSize():], []byte("vela-live"))
	if err != nil {
		t.Fatal(err)
	}
	var c liveCursor
	if err := json.Unmarshal(b, &c); err != nil {
		t.Fatal(err)
	}
	near, err := i.nextLiveCursor(c, 9995, c.Snapshot)
	if err != nil {
		t.Fatal(err)
	}
	status, page = request(list + "&cursor=" + url.QueryEscape(near))
	if status != 200 || len(page["items"].([]any)) != 10 {
		t.Fatal("page before the limit failed", status, page)
	}
	if page["continuation"] != "exhausted" || page["nextCursor"] != nil {
		t.Fatalf("listing handed out a cursor past offset 10,000: %v", page)
	}
	// A cursor that ends exactly at the limit still continues.
	at, err := i.nextLiveCursor(c, 9990, c.Snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if status, page = request(list + "&cursor=" + url.QueryEscape(at)); status != 200 || page["continuation"] != "more" {
		t.Fatal("page ending at the limit stopped early", status, page)
	}
}
