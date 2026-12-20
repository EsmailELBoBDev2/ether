package perfharness

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"testing"

	"github.com/braedonsaunders/ether/internal/conform"
)

func TestRouteSweepRegisteredConsoleCatalogSearchColdAndWarm(t *testing.T) {
	const path = "/ether/api/catalog/search"
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+path, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "q=star&limit=20" || r.Header.Get("X-Ether-Admin-Token") != "test-owner" {
			t.Errorf("unexpected console search query or authorization: %s", r.URL.RawQuery)
			http.Error(w, "unexpected request", http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte(`{"results":[{"key":"1"}]}`))
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	address, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(address.Port())
	if err != nil {
		t.Fatal(err)
	}
	viewer := Viewer{ID: 1, Username: "owner", PlexToken: "test-owner"}
	runner := NewRunner(port, true, []Viewer{viewer})
	client := console()
	runner.SetMatrixRoutes(MatrixRoutes{"console": {{Method: http.MethodPost, Pattern: path}}})
	key := MatrixRouteKey{Surface: "console", Method: http.MethodPost, Pattern: path}
	if !sweepReadRegistration(key) || sweepReadRegistration(MatrixRouteKey{Surface: "console", Method: http.MethodPost, Pattern: "/ether/api/catalog/browse"}) {
		t.Fatal("expected only the named console search POST to be a registered read")
	}
	session := runner.session(viewer, client)
	request := sweepRequest{key: key, client: client, step: runner.sweepStep(client, session, key, "/catalog/search")}
	if phases := request.phases(); !slices.Equal(phases, []string{"cold", "warm"}) {
		t.Fatalf("console search phases = %v", phases)
	}
	for _, phase := range request.phases() {
		result := runner.do(t.Context(), "sweep-"+phase, client, session, request.step)
		if result.Status != http.StatusOK || result.Err != "" || result.Step != "catalog search" ||
			request.registration(result) != key || !sweepRegistrationMatches(key, "POST /api/catalog/search") {
			t.Fatalf("%s console search = %+v", phase, result)
		}
	}
	keyCold := request.sampleKey("cold")
	sample := SweepSample{Status: http.StatusOK, Trace: TraceRecord{Writes: 1}}
	failures := CompareRouteSweep(io.Discard, SweepResults{keyCold: sample}, SweepResults{keyCold: sample})
	if len(failures) != 1 || !slices.Contains(failures[0].Verdicts, sweepWriteVerdict) {
		t.Fatalf("unexpected console search writes did not fail: %+v", failures)
	}
}

func TestMatrixRoutePrefersExactMountedLeaf(t *testing.T) {
	runner := &Runner{http: &http.Client{}}
	runner.SetMatrixRoutes(MatrixRoutes{"console": []conform.Route{
		{Method: "*", Pattern: "/ether/api/example/"},
		{Method: "GET", Pattern: "/ether/api/example/{$}"},
		{Method: "GET", Pattern: "/ether/api/example/{id}"},
	}})
	for path, want := range map[string]string{
		"/ether/api/example/":   "GET /ether/api/example/{$}",
		"/ether/api/example/42": "GET /ether/api/example/{id}",
	} {
		if got := runner.matrixRoute("console", "GET", path); got != want {
			t.Errorf("%s = %q, want %q", path, got, want)
		}
	}
}

func TestMatrixRouteRespectsPlexPathConstraints(t *testing.T) {
	runner := &Runner{http: &http.Client{}}
	runner.SetMatrixRoutes(MatrixRoutes{"plex": {
		{Method: "GET", Pattern: "/library/parts/{part}/{changestamp:[0-9]+}/{file}"},
		{Method: "GET", Pattern: "/library/parts/{part}/{file}"},
		{Method: "*", Pattern: "/{ttype:video|music|audio|subtitles}/:/transcode/universal/ping"},
	}})
	for path, want := range map[string]string{
		"/library/parts/17/12345/file.mp4":   "GET /library/parts/{part}/{changestamp:[0-9]+}/{file}",
		"/library/parts/17/asset/file.mp4":   "",
		"/library/parts/17/file.mp4":         "GET /library/parts/{part}/{file}",
		"/video/:/transcode/universal/ping":  "* /{ttype:video|music|audio|subtitles}/:/transcode/universal/ping",
		"/photos/:/transcode/universal/ping": "",
	} {
		if got := runner.matrixRoute("plex", http.MethodGet, path); got != want {
			t.Errorf("%s = %q, want %q", path, got, want)
		}
	}
}

func TestSweepConsoleExactRootAliases(t *testing.T) {
	const root = "/ether/api/database"
	runner := &Runner{http: &http.Client{}}
	runner.SetMatrixRoutes(addSweepConsoleRootAliases(MatrixRoutes{"console": {
		{Method: "*", Pattern: root},
		{Method: "*", Pattern: root + "/"},
		{Method: http.MethodGet, Pattern: root + "/{$}"},
		{Method: http.MethodHead, Pattern: root + "/{$}"},
	}}))
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		for path, pattern := range map[string]string{root: root, root + "/": root + "/{$}"} {
			if got, want := runner.matrixRoute("console", method, path), method+" "+pattern; got != want {
				t.Errorf("%s %s matched %q, want %q", method, path, got, want)
			}
			key := MatrixRouteKey{Surface: "console", Method: method, Pattern: pattern}
			if !sweepRegistrationMatches(key, "GET /api/database/{$}") {
				t.Errorf("%s %s rejected the serving GET registration", method, path)
			}
		}
		if got := runner.matrixRoute("console", method, root+"/unregistered"); got != "" {
			t.Errorf("%s matched an unregistered descendant as %q", method, got)
		}
	}
}
