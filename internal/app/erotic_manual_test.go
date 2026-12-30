package app

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/braedonsaunders/ether/internal/catalog"
	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
	"github.com/braedonsaunders/ether/internal/tmdb"
)

// The owner finds and attaches a softcore film by hand with the switch off.
func TestEroticAddByHand(t *testing.T) {
	const film = `{"id":888,"title":"SorrelQuartz","release_date":"2001-04-10","softcore":true}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/search/movie":
			_, _ = io.WriteString(w, `{"page":1,"total_pages":1,"total_results":1,"results":[`+film+`]}`)
		case "/movie/888":
			_, _ = io.WriteString(w, film)
		default:
			_, _ = io.WriteString(w, `{"genres":[]}`)
		}
	}))
	defer srv.Close()
	client := tmdb.New("fixture", slog.Default(), tmdb.WithBaseURL(srv.URL), tmdb.WithRateLimit(100000, 100000), tmdb.WithMaxRetries(0))
	defer client.Close()
	cat, err := catalog.New(store.OpenTest(t), client, config.Catalog{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cat.Close()
	cfg, err := config.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	a := &App{cfg: cfg, catalog: cat, metadataSources: cat.MetadataSources(), log: quietLog()}
	found, err := a.SearchMetadataMatches(t.Context(), core.MetadataTMDB, core.MetadataSearch{Title: "SorrelQuartz", Type: core.TypeMovie})
	if err != nil || len(found) != 1 {
		t.Fatalf("found %d err %v", len(found), err)
	}
	// Fix Match by a TMDB or IMDb id looks the title up.
	byID, err := a.lookupMetadataMatches(catalog.Keeping(t.Context()), cat.MetadataSources().Get(core.MetadataTMDB), core.TypeMovie, []core.ProviderRef{found[0].Ref})
	if err != nil || len(byID) != 1 {
		t.Fatalf("by id: found %d err %v", len(byID), err)
	}
	if _, err := a.AttachFileMatch(t.Context(), found[0].Ref, core.ManualTitleSource{}); err != nil {
		t.Fatal(err)
	}
}
