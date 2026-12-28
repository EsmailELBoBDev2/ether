package extras

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

// No trailers for a title Plex wasn't asked about yet isn't Plex's answer, and
// neither is a lookup that failed. Neither of them is kept for a day.
func TestEmptyListOfUnknownTitleIsNotKeptADay(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		most time.Duration
	}{{"unknown", nil, 5 * time.Minute}, {"failed", errors.New("down"), 0}} {
		t.Run(tc.name, func(t *testing.T) {
			db := store.OpenTest(t)
			at := time.Unix(1_800_000_000, 0)
			s := New(Options{DB: db, Now: func() time.Time { return at },
				Config:   func() config.Extras { return config.Extras{Enabled: true} },
				LookPath: func(string) (string, error) { return "", errors.New("none") },
				Discover: NewPlexDiscover(PlexDiscoverOptions{
					Token:       func() string { return "fixture" },
					CachedGUID:  func(context.Context, core.RatingKey) string { return "" },
					ResolveGUID: func(context.Context, core.RatingKey) (string, error) { return "", tc.err },
				})})
			defer s.Close()
			film := core.Title{Key: core.MovieKey(550), Type: core.TypeMovie, IDs: core.IDs{TMDB: 550}, Title: "Fjord Harbor"}
			if list, err := s.List(t.Context(), &film, "en"); len(list) != 0 || (err != nil) != (tc.err != nil) {
				t.Fatalf("List = %v, %v", list, err)
			}
			var until int64
			if err := db.QueryRow(`SELECT COALESCE(MAX(expires_at),0) FROM extras_lists`).Scan(&until); err != nil {
				t.Fatal(err)
			}
			if kept := time.Unix(until, 0).Sub(at); kept > tc.most {
				t.Errorf("the empty list is kept for %v, want at most %v", kept, tc.most)
			}
		})
	}
}

// The list that was asked for while the title's identity was still looked up
// is there for the next opening, which knows it. Plex isn't asked again.
func TestListOfTitleFoundMeanwhileIsKept(t *testing.T) {
	const guid = "plex://movie/5d7768265af944001f1f6976"
	for _, tc := range []struct{ name, rows string }{
		{"trailer", `{"ratingKey":"ex1","title":"Official Trailer","subtype":"trailer","extraType":1,"Media":[{"container":"mp4","videoCodec":"h264","audioCodec":"aac","height":1080,"url":"https://cdn.example/trailer.mp4"}]}`},
		{"none", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var asked atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				asked.Add(1)
				io.WriteString(w, `{"MediaContainer":{"size":`+map[bool]string{true: "0", false: "1"}[tc.rows == ""]+`,"Metadata":[`+tc.rows+`]}}`)
			}))
			defer upstream.Close()
			var known atomic.Value
			known.Store("")
			s := New(Options{DB: store.OpenTest(t),
				Config:   func() config.Extras { return config.Extras{Enabled: true} },
				LookPath: func(string) (string, error) { return "", errors.New("none") },
				Discover: NewPlexDiscover(PlexDiscoverOptions{BaseURL: upstream.URL, HTTP: upstream.Client(),
					Token:       func() string { return "fixture" },
					CachedGUID:  func(context.Context, core.RatingKey) string { return known.Load().(string) },
					ResolveGUID: func(context.Context, core.RatingKey) (string, error) { known.Store(guid); return guid, nil },
				})})
			defer s.Close()
			film := core.Title{Key: core.MovieKey(550), Type: core.TypeMovie, IDs: core.IDs{TMDB: 550}, Title: "Fjord Harbor"}
			for range 2 {
				if list, err := s.List(t.Context(), &film, "en"); err != nil || (len(list) == 0) != (tc.rows == "") {
					t.Fatalf("List = %v, %v", list, err)
				}
			}
			if asked.Load() != 1 {
				t.Errorf("Plex was asked for the list %d times, want once", asked.Load())
			}
		})
	}
}
