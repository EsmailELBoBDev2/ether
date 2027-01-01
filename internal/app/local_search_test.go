package app

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/braedonsaunders/ether/internal/tmdb"
)

// A lookup TMDB never answered must be an error, so the scan tries the file
// again; an empty answer would leave it in "needs a look" with no candidates.
func TestLocalSearchReportsUnansweredLookup(t *testing.T) {
	down := true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/search/movie" {
			http.NotFound(w, r)
			return
		}
		if down || r.URL.Query().Get("primary_release_year") != "" || r.URL.Query().Get("year") != "" {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_, _ = io.WriteString(w, `{"page":1,"results":[{"id":7,"title":"A Film","release_date":"2020-01-01"}]}`)
	}))
	defer srv.Close()
	// A client per case, so the failures of one don't pause the next.
	newSearch := func() *localTMDBSearch {
		return newLocalTMDBSearch(tmdb.New("fixture", quietLog(), tmdb.WithBaseURL(srv.URL), tmdb.WithRateLimit(100000, 100000), tmdb.WithMaxRetries(0)))
	}

	if got, err := newSearch().Search(context.Background(), "A Film", 2020, "movie"); err == nil {
		t.Fatalf("every search failed: got %+v and no error", got)
	}
	down = false
	got, err := newSearch().Search(context.Background(), "A Film", 2020, "movie")
	if err != nil || len(got) != 1 || got[0].IDs.TMDB != 7 {
		t.Fatalf("one search answered: got %+v, %v", got, err)
	}
}
