package cardigann

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/braedonsaunders/ether/internal/core"
)

func TestKeepSolvePreservesSession(t *testing.T) {
	var mu sync.Mutex
	var seenSessions []string
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sess := ""
		if c, err := r.Cookie("session"); err == nil {
			sess = c.Value
		}
		mu.Lock()
		seenSessions = append(seenSessions, fmt.Sprintf("%s ua=%s", sess, r.UserAgent()))
		mu.Unlock()
		c, err := r.Cookie("cf_clearance")
		if err != nil || c.Value != "solved" || r.UserAgent() != "SolverBrowser/1.0" {
			w.Header().Set("Server", "cloudflare")
			w.WriteHeader(http.StatusServiceUnavailable)
			fmt.Fprint(w, challengePage)
			return
		}
		fmt.Fprint(w, `<ul><li><span>Film 2020 1080p</span><a href="magnet:?xt=urn:btih:abababababababababababababababababababab">m</a></li></ul>`)
	}))
	defer site.Close()
	flareCalls := 0
	flare := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in map[string]any
		_ = json.NewDecoder(r.Body).Decode(&in)
		mu.Lock()
		flareCalls++
		mu.Unlock()
		host := strings.TrimPrefix(site.URL, "http://")
		host = host[:strings.IndexByte(host, ':')]
		// The solver's browser is not signed in: the site hands it a fresh
		// anonymous session cookie alongside the clearance cookie.
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok", "solution": map[string]any{
			"url": in["url"], "status": 200, "userAgent": "SolverBrowser/1.0", "response": "<html></html>",
			"cookies": []map[string]any{
				{"name": "cf_clearance", "value": "solved", "domain": "." + host, "path": "/"},
				{"name": "session", "value": "anonymous", "domain": "." + host, "path": "/"},
			},
		}})
	}))
	defer flare.Close()
	r := testRunner(t, loadDef(t, "cf.yml"), site.URL, runnerSetup{flare: flare.URL})
	r.http.importCookies(r.site, []savedCookie{{Name: "session", Value: "signed-in"}})

	keep := core.WithIndexerPurpose(core.WithKeptBackground(t.Context()), core.IndexerPurposeKeep)
	rows, err := r.Search(keep, core.SearchRequest{Type: core.TypeMovie, Title: "Film"}, nil, nil, nil)
	if err != nil || len(rows) != 1 {
		t.Fatalf("Keep rows %d, err %v", len(rows), err)
	}
	rows, err = r.Search(core.WithExplicitPlay(t.Context()), core.SearchRequest{Type: core.TypeMovie, Title: "Film 2"}, nil, nil, nil)
	mu.Lock()
	defer mu.Unlock()
	if err != nil || len(rows) != 1 || flareCalls != 1 || len(seenSessions) != 3 || seenSessions[1] != "signed-in ua=SolverBrowser/1.0" || seenSessions[2] != seenSessions[1] {
		t.Fatalf("Play rows %d, err %v, solves %d, sessions %v", len(rows), err, flareCalls, seenSessions)
	}
}
