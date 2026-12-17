package perfharness

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
)

type SweepSample struct {
	Trace  TraceRecord
	Work   SweepWork
	Issue  string
	Skip   string
	Shape  string
	Status int
}

// SweepWork describes work the plan can do before returning SQL rows.
type SweepWork struct {
	ScanRows int64
	SortRows int64
}

type SweepKey struct {
	MatrixRouteKey
	Phase string
}

type SweepResults map[SweepKey]SweepSample

type sweepRequest struct {
	key    MatrixRouteKey
	client Client
	step   Step
	skip   string
}

func sweepMethod(step Step) string {
	if step.Method == "" {
		return http.MethodGet
	}
	return step.Method
}

// SweepWorker owns an HTTP listener, a private database clone and its trace
// collector. Routes within each worker are measured sequentially.
type SweepWorker struct {
	Port  int
	Cold  func(reuseStatic bool) error
	Trace func(string) (TraceRecord, SweepWork, error)
}

// SweepRoutes drives the registered routes. Scenarios supply request shapes,
// sign-in and fixture discovery, while the inventory determines coverage.
func (r *Runner) SweepRoutes(ctx context.Context, owner, portal Viewer, inventory MatrixRoutes, skips map[MatrixRouteKey]string, tools []SweepTool, setup func() ([]SweepWorker, error), progress func(SweepKey, SweepSample)) (SweepResults, error) {
	matching := make(MatrixRoutes, len(inventory))
	for surface, routes := range inventory {
		matching[surface] = slices.Clone(routes)
		if surface != "vela" {
			continue
		}
		head := map[string]bool{}
		for _, route := range routes {
			if route.Method == http.MethodHead {
				head[route.Pattern] = true
			}
		}
		for _, route := range routes {
			if route.Method == http.MethodGet && !head[route.Pattern] {
				route.Method = http.MethodHead
				matching[surface] = append(matching[surface], route)
			}
		}
	}
	r.SetMatrixRoutes(matching)
	clients := Only(MatrixClients(true, false), []string{"plex-appletv", "infuse-jellyfin", "emby-sdk", "vela", "console"})
	requests := []sweepRequest{}
	for _, client := range clients {
		s := r.session(owner, client)
		if client.SignIn != nil {
			login := s
			if client.Surface == "console" {
				login = r.session(portal, client)
			}
			res := r.do(ctx, "sweep-setup", client, login, *client.SignIn)
			if res.Err != "" || login.vars["token"] == "" {
				return nil, fmt.Errorf("%s fixture sign-in failed (HTTP %d)", client.Surface, res.Status)
			}
			if client.Surface == "console" {
				s.vars["token"] = login.vars["token"]
			}
		}
		mount := client.SharedPrefix + client.Prefix
		// Use existing fixture discovery, without executing mutation workflows.
		for _, step := range client.Steps {
			if step.Discover != nil && sweepMethod(step) == http.MethodGet && step.Stream == 0 {
				r.do(ctx, "sweep-setup", client, s, step)
			}
		}
		for _, step := range sweepFixtureSteps(client) {
			r.do(ctx, "sweep-setup", client, s, step)
		}
		explicit := map[MatrixRouteKey]bool{}
		for _, entry := range inventory[client.Surface] {
			explicit[MatrixRouteKey{client.Surface, entry.Method, entry.Pattern}] = true
		}
		for _, entry := range inventory[client.Surface] {
			methods := []string{entry.Method}
			if entry.Method == "*" || (entry.Method == http.MethodGet && client.Surface == "vela") {
				// ServeMux supplies implicit HEAD for a GET registration.
				methods = []string{http.MethodGet, http.MethodHead}
			}
			for _, method := range methods {
				if method != http.MethodGet && method != http.MethodHead {
					continue
				}
				key := MatrixRouteKey{client.Surface, method, entry.Pattern}
				if entry.Method != method && explicit[key] {
					continue
				}
				registered := MatrixRouteKey{client.Surface, entry.Method, entry.Pattern}
				reason := skips[registered]
				if reason == "" {
					reason = skips[key]
				}
				if reason == "" {
					reason = skips[MatrixRouteKey{client.Surface, "*", entry.Pattern}]
				}
				if reason == "" && method == http.MethodHead {
					reason = skips[MatrixRouteKey{client.Surface, http.MethodGet, entry.Pattern}]
				}
				relative, mounted := strings.CutPrefix(entry.Pattern, mount)
				if !mounted {
					return nil, fmt.Errorf("%s: registered outside client mount %q", entry.Pattern, mount)
				}
				if client.Surface == "plex" && relative == "/library/sections/{section}/{sub}" && reason == "" {
					// These requests share a router pattern but have different SQL plans.
					for _, leaf := range []string{"all", "collections", "categories", "firstCharacter"} {
						variant := key
						variant.Pattern = mount + "/library/sections/{section}/" + leaf
						step := Step{Method: method, Class: classBrowse,
							Path: "/library/sections/{movieSection}/" + leaf + "?type=1&X-Plex-Container-Start=0&X-Plex-Container-Size=50"}
						requests = append(requests, sweepRequest{key: variant, client: client, step: step})
					}
				}
				step := r.sweepStep(client, s, key, relative)
				if client.Surface == "console" {
					switch {
					case relative == "/me" || strings.HasPrefix(relative, "/me/"):
						step.Headers = sweepPortalHeader
					case relative == "/viewer-groups":
						step.Headers = sweepOwnerHeader
					}
				}
				requests = append(requests, sweepRequest{key, client, step, reason})
			}
		}
	}
	mcp := mcpClient()
	for _, step := range mcp.Steps[:2] {
		r.do(ctx, "sweep-setup", mcp, r.session(owner, mcp), step)
	}
	for _, tool := range tools {
		args, reason := tool.arguments(r.session(owner, clients[0]).vars, owner)
		step := Step{Name: tool.Name, Class: classConsole, Method: http.MethodPost,
			Body:   fmt.Sprintf(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":%q,"arguments":%s}}`, tool.Name, args),
			Accept: acceptSweepTool,
		}
		requests = append(requests, sweepRequest{MatrixRouteKey{"mcp", http.MethodPost, "/ether/mcp tools/call " + tool.Name}, mcp, step, reason})
	}
	slices.SortStableFunc(requests, func(a, b sweepRequest) int {
		return cmp.Or(cmp.Compare(staticSweepRank(a.key), staticSweepRank(b.key)), cmp.Compare(a.key.Surface, b.key.Surface), cmp.Compare(a.key.Pattern, b.key.Pattern), cmp.Compare(a.key.Method, b.key.Method))
	})
	requests = slices.CompactFunc(requests, func(a, b sweepRequest) bool { return a.key == b.key })
	workers, err := setup()
	if err != nil {
		return nil, err
	}
	if len(workers) == 0 {
		return nil, errors.New("no route sweep workers available")
	}
	results := SweepResults{}
	errs := make([]error, len(workers))
	var mu sync.Mutex
	var running sync.WaitGroup
	for workerID, worker := range workers {
		running.Go(func() {
			for n := workerID; n < len(requests); n += len(workers) {
				request := requests[n]
				if err := ctx.Err(); err != nil {
					errs[workerID] = err
					return
				}
				prepared := r.session(owner, request.client)
				s := &session{Viewer: prepared.Viewer, vars: maps.Clone(prepared.vars)}
				queue := request.key.Surface == "plex" && request.key.Pattern == "/playQueues/{pq}"
				row := request.key.Surface == "vela" && request.key.Pattern == "/vela/v0/rows/{id}"
				_, missing, pathOK := expand(request.step.Path, s.vars)
				if request.skip == "" && (pathOK || queue || row) {
					if err := worker.Cold(staticSweepRank(request.key) == 0); err != nil {
						errs[workerID] = fmt.Errorf("%s %s: cold setup: %w", request.key.Method, request.key.Pattern, err)
						return
					}
					// These handles refer to memory that is lost on restart.
					switch {
					case queue:
						setupResult := r.doAt(ctx, "sweep-setup", request.client, s, sweepPlexQueue(s.vars), worker.Port)
						worker.Trace(setupResult.Tag)
					case row:
						delete(s.vars, "velaHomeRow")
						setupResult := r.doAt(ctx, "sweep-setup", request.client, s, Step{Name: "sweep row handle", Path: "/rows?limit=24", Discover: discoverMatrixVelaRows}, worker.Port)
						worker.Trace(setupResult.Tag)
					}
					_, missing, pathOK = expand(request.step.Path, s.vars)
				}
				predecessorUnsettled := false
				for _, phase := range []string{"cold", "warm"} {
					key := SweepKey{request.key, phase}
					sample := SweepSample{Skip: request.skip, Shape: request.step.Name}
					if request.skip == "" && !pathOK {
						sample.Issue = "missing fixture parameter {" + missing + "}"
					}
					if predecessorUnsettled {
						sample.Issue = "cold request did not settle"
					} else if request.skip == "" && pathOK {
						step := request.step
						step.Name = request.key.Method + " " + request.key.Pattern
						res := r.doAt(ctx, "sweep-"+phase, request.client, s, step, worker.Port)
						sample.Status = res.Status
						record, work, workErr := worker.Trace(res.Tag)
						sample.Work = work
						if res.Skipped != "" {
							sample.Issue = res.Skipped
						} else if res.Err != "" && !sweepGuideRetry(key, res) {
							// The outcome may contain arbitrary response data. Keep
							// the shared report limited to status and error category.
							sample.Issue = fmt.Sprintf("request failed (HTTP %d)", res.Status)
						}
						switch {
						case record.Unsettled:
							predecessorUnsettled = true
							sample.Issue = "background work did not settle"
						case sample.Issue != "":
						case record.Tag == "":
							sample.Issue = "missing per-request database trace"
						case record.Method != key.Method || record.Status != sample.Status:
							sample.Issue = "trace method or status differs from the measured response"
						case !sweepRegistrationMatches(key.MatrixRouteKey, record.Registration):
							sample.Issue = "served by a different registration (" + record.Registration + ")"
						case workErr != nil:
							sample.Issue = workErr.Error()
						}
						if !record.Unsettled {
							sample.Trace = record
						}
					}
					mu.Lock()
					results[key] = sample
					progress(key, sample)
					mu.Unlock()
				}
			}
		})
	}
	running.Wait()
	return results, errors.Join(errs...)
}

func (r *Runner) sweepStep(client Client, s *session, key MatrixRouteKey, relative string) Step {
	mount := client.SharedPrefix + client.Prefix
	if path := sweepSpecialPath(key); path != "" {
		return Step{Name: "sweep " + key.Pattern, Method: key.Method, Class: classStatic, Path: path}
	}
	// Prefer the real client's request when it can reach this registration.
	// Its query, headers and body often carry the window or a second fixture ID.
	for _, step := range client.Steps {
		method := sweepMethod(step)
		if step.Stream != 0 || (method != key.Method && !(key.Method == http.MethodHead && method == http.MethodGet)) ||
			step.ExpectedStatus >= 400 {
			continue
		}
		path, _, ok := expand(step.Path, s.vars)
		if !ok {
			continue
		}
		pattern := r.matrixRoute(client.Surface, key.Method, strings.SplitN(mount+path, "?", 2)[0])
		if pattern == key.Method+" "+key.Pattern || pattern == "* "+key.Pattern {
			step.Method, step.Discover = key.Method, nil
			if key.Method == http.MethodHead {
				step.Accept = nil
			}
			return step
		}
	}
	path := routePlaceholder.ReplaceAllStringFunc(relative, func(token string) string {
		if token == "{$}" {
			return ""
		}
		name, _, _ := strings.Cut(strings.Trim(token, "{}"), ":")
		name = strings.TrimSuffix(name, "...")
		if value := sweepPathValue(key, name, s.vars); value != "" {
			return value
		}
		// An unknown parameter fails coverage and identifies the fixture
		// needed for a new route instead of silently measuring a 404.
		return "{missing_" + strings.Trim(name, "*") + "}"
	})
	// Fixed windows keep both libraries answering the same logical request.
	query := url.Values{}
	switch client.Surface {
	case "plex":
		query.Set("X-Plex-Container-Start", "0")
		query.Set("X-Plex-Container-Size", "24")
		query.Set("count", "12")
		query.Set("limit", "24")
	case "jellyfin", "emby":
		query.Set("Limit", "24")
		query.Set("userId", s.vars["userId"])
	case "console", "vela":
		query.Set("limit", "24")
	}
	if strings.Contains(strings.ToLower(relative), "search") {
		query.Set("query", "star")
		query.Set("q", "star")
		query.Set("searchTerm", "star")
	}
	if len(query) > 0 {
		path += "?" + query.Encode()
	}
	return Step{Method: key.Method, Class: classStatic, Path: path}
}

func sweepPathValue(key MatrixRouteKey, name string, vars map[string]string) string {
	if value := vars[name]; value != "" {
		return value
	}
	p := strings.ToLower(key.Pattern)
	switch key.Surface {
	case "plex":
		switch name {
		case "key":
			return vars["movieKey"]
		case "section":
			return vars["movieSection"]
		case "pq":
			return vars["playQueueID"]
		case "guide":
			return "matrix-sports"
		case "category":
			return "sports"
		case "history":
			return vars["sweepHistory"]
		case "dvr":
			return "1"
		case "row":
			return "live-for-you"

		case "ttype":
			return "video"
		case "type":
			return "movie"
		}
	case "jellyfin", "emby":
		if name == "playlistId" {
			return vars["matrixPlaylist"]
		}
		if name == "name" {
			switch {
			case strings.Contains(p, "genre"):
				return "Drama"
			case strings.Contains(p, "/studios/"):
				return "Sweep%20Studio"
			}
		}
		if name == "id" || name == "itemId" {
			switch {
			case strings.Contains(p, "/users/{id}"):
				return vars["userId"]
			case strings.Contains(p, "/shows/"):
				return vars["seriesId"]
			case strings.Contains(p, "/livetv/channels/"):
				return vars["mbLiveChannel"]
			case strings.Contains(p, "/livetv/programs/"):
				return vars["mbLiveProgram"]
			default:
				return vars["movieId"]
			}
		}
	case "vela":
		if name == "id" {
			switch {
			case strings.Contains(p, "/titles/"):
				return vars["velaMovie"]
			case strings.Contains(p, "/playlists/"):
				return vars["velaPlaylist"]
			case strings.Contains(p, "/libraries/"):
				return vars["movieLibrary"]
			case strings.Contains(p, "/collections/"):
				return vars["velaCollection"]
			case strings.Contains(p, "/people/"):
				return vars["velaPerson"]
			}
		}
		if name == "field" {
			return "genre"
		}
	case "console":
		switch {
		case name == "key" && strings.Contains(p, "/pages/"):
			return "home"
		case name == "key":
			return vars["consoleMovieKey"]
		case name == "show":
			return vars["consoleKey"]
		case name == "user":
			return vars["viewerId"]
		case name == "id" && strings.Contains(p, "/collections/"):
			return vars["sweepCollection"]
		case name == "id" && (strings.Contains(p, "/stats/plays/") || strings.Contains(p, "/activity/plays/")):
			return "route-sweep-play"
		case name == "plugin":
			return vars["consolePlugin"]
		case name == "field" || name == "facet":
			return "genre"
		case name == "library":
			return "1"
		case name == "ref":
			return vars["consoleItemRef"]
		case name == "app" && strings.Contains(p, "/releases/"):
			return "radarr"
		case name == "surface" && strings.Contains(p, "/me/apps/"):
			return "jellyfin"
		case name == "id" && strings.Contains(p, "/setup/presets/"):
			return "torrentio"
		case name == "id" && strings.Contains(p, "/viewers/"):
			return vars["viewerId"]
		case name == "id" && strings.Contains(p, "/users/"):
			return vars["viewerId"]
		case name == "id" && strings.Contains(p, "/frontends/"):
			return "jellyfin"
		case name == "id" && strings.Contains(p, "/libraries/"):
			return vars["pluginLibrary"]
		case name == "surface" && strings.Contains(p, "/apps/"):
			return "jellyfin"
		}
	}
	switch name {
	case "index", "offset", "start":
		return "0"
	case "language":
		return "eng"
	case "page":
		return "home"
	case "type", "kind", "imageType":
		return "Primary"
	}
	return ""
}

// SweepTool mirrors the registered HTTP-visible MCP tool's input schema.
type SweepTool struct {
	Name        string
	Schema      map[string]any
	FixtureArgs json.RawMessage
}

func (tool SweepTool) arguments(vars map[string]string, owner Viewer) ([]byte, string) {
	// These tools require outside services or resources absent from the fixture.
	switch tool.Name {
	case "web_search", "web_fetch", "collection_draft":
		return nil, "requires an external network or generation provider"
	case "approval_status", "flow_get", "flow_runs", "release_health":
		return nil, "requires a staged approval, flow or provider release"
	}
	if tool.FixtureArgs != nil {
		return tool.FixtureArgs, ""
	}
	fixture := map[string]any{
		"query": "star", "titleKey": vars["movieKey"], "viewerId": owner.ID,
		"pageSize": 24, "limit": 24, "pageId": "home",
	}
	args := map[string]any{}
	properties, _ := tool.Schema["properties"].(map[string]any)
	for key := range properties {
		if value, ok := fixture[key]; ok && value != "" {
			args[key] = value
		}
	}
	// Check new required inputs explicitly. RPC errors otherwise look like
	// successful HTTP responses and can mask work behind validation.
	schema, _ := json.Marshal(tool.Schema)
	var required struct{ Required []string }
	_ = json.Unmarshal(schema, &required)
	for _, key := range required.Required {
		if _, ok := args[key]; !ok {
			// Use an invalid call to surface missing fixture coverage as a failure.
			return []byte("{}"), ""
		}
	}
	body, _ := json.Marshal(args)
	return body, ""
}

func acceptSweepTool(body []byte) bool {
	var response struct {
		Result *struct {
			IsError           bool
			StructuredContent struct{ OK *bool }
		}
		Error json.RawMessage
	}
	if json.Unmarshal(body, &response) != nil || response.Result == nil || response.Result.IsError || len(response.Error) != 0 {
		return false
	}
	ok := response.Result.StructuredContent.OK
	return ok == nil || *ok
}

// Only these responses are independent of serving caches. Requests still get
// their own request memo and a worker discards the clone after any write.
func staticSweepRank(key MatrixRouteKey) int {
	switch key.Pattern {
	case "/identity", "/clients/profiles", "/clients/profiles/", "/updater/status",
		"/jellyfin/System/Ping", "/emby/System/Ping":
		return 0
	default:
		return 1
	}
}

func sweepGuideRetry(key SweepKey, response Result) bool {
	if key.Surface != "plex" || key.Phase != "cold" || response.Status != http.StatusServiceUnavailable || !response.retryAfter {
		return false
	}
	switch key.Pattern {
	case "/tv.plex.providers.epg.xmltv:1/categories/{category}/channels",
		"/tv.plex.providers.epg.xmltv:1/watchnow/all",
		"/tv.plex.providers.epg.xmltv:1/watchnow/tonight",
		"/tv.plex.providers.epg.xmltv:1/watchnow/categories/{category}":
		// The Plex contract asks clients to retry while its day index warms.
		// Keep the work of that first attempt and require the warm reply to pass.
		return true
	}
	return false
}

func sweepRegistrationMatches(key MatrixRouteKey, registration string) bool {
	method, pattern, ok := strings.Cut(registration, " ")
	if !ok {
		return false
	}
	switch key.Surface {
	case "mcp":
		return method == "*" && pattern == "/ether/mcp"
	case "plex":
		if pattern == "/library/sections/{section}/{sub}" {
			switch key.Pattern {
			case "/library/sections/{section}/all", "/library/sections/{section}/collections",
				"/library/sections/{section}/categories", "/library/sections/{section}/firstCharacter":
				pattern = key.Pattern
			}
		}
	case "console":
		pattern = "/ether" + pattern
	case "jellyfin", "emby":
		pattern = "/" + key.Surface + pattern
	}
	return pattern == key.Pattern && (method == key.Method || method == "*" ||
		key.Method == http.MethodHead && method == http.MethodGet && (key.Surface == "console" || key.Surface == "vela"))
}

// CompareRouteSweep reports every registration and ranks failing requests by
// writes, read growth, scan growth, then large-library DB time.
// SweepAllowList lists route-specific exceptions by measurement. Coverage and
// request failures are never waived by the allow-list.
type SweepAllowList map[MatrixRouteKey]map[string]string

func CompareRouteSweep(w io.Writer, small, large SweepResults, exceptions ...SweepAllowList) int {
	keys := make(map[SweepKey]bool, len(small)+len(large))
	for key := range small {
		keys[key] = true
	}
	for key := range large {
		keys[key] = true
	}
	type row struct {
		key    SweepKey
		s, l   SweepSample
		why    string
		failed bool
	}
	rows := make([]row, 0, len(keys))
	failures := 0
	for key := range keys {
		s, sok := small[key]
		l, lok := large[key]
		var issues []string
		writes := func(sample SweepSample) int64 {
			return sample.Trace.Writes + sample.Trace.WriteTransactions
		}
		if !sok || !lok || s.Skip != l.Skip {
			issues = append(issues, "different route coverage across scales")
		}
		if s.Skip == "" && l.Skip == "" && s.Shape != l.Shape {
			issues = append(issues, "different fixture request shapes across scales")
		}
		if s.Issue != "" {
			issues = append(issues, "small: "+s.Issue)
		}
		if l.Issue != "" {
			issues = append(issues, "large: "+l.Issue)
		}
		var waived []string
		violation := func(metric, issue string) {
			for _, list := range exceptions {
				if reason := list[key.MatrixRouteKey][metric]; reason != "" {
					waived = append(waived, issue+" ("+reason+")")
					return
				}
			}
			issues = append(issues, issue)
		}
		if (key.Method == http.MethodGet || key.Method == http.MethodHead || key.Surface == "mcp") && max(writes(s), writes(l)) > 0 {
			violation("write", "write on read")
		}
		if sok && lok && s.Skip == "" && l.Skip == "" && s.Issue == "" && l.Issue == "" {
			if l.Trace.Reads > s.Trace.Reads {
				violation("reads", "read statements grow")
			}
			if l.Trace.Rows > s.Trace.Rows {
				violation("rows", "rows returned by SQL grow")
			}
			if l.Work.ScanRows > s.Work.ScanRows {
				violation("scanned-rows", "estimated scan rows grow")
			}
			if l.Work.SortRows > s.Work.SortRows {
				violation("sort-rows", "estimated temporary sort input grows")
			}
			if l.Trace.Writes > s.Trace.Writes || l.Trace.WriteTransactions > s.Trace.WriteTransactions {
				violation("write-growth", "writes grow")
			}
		}
		verdict := "ok"
		if len(issues) > 0 {
			verdict = "FAIL: " + strings.Join(issues, "; ")
			failures++
		} else if s.Skip != "" {
			verdict = "skip: " + s.Skip
		} else if len(waived) > 0 {
			verdict = "allowed: " + strings.Join(waived, "; ")
		}
		rows = append(rows, row{key, s, l, verdict, len(issues) > 0})
	}
	slices.SortFunc(rows, func(a, b row) int {
		if a.failed != b.failed {
			if a.failed {
				return -1
			}
			return 1
		}
		writes := func(r row) int64 {
			return max(r.s.Trace.Writes+r.s.Trace.WriteTransactions, r.l.Trace.Writes+r.l.Trace.WriteTransactions)
		}
		return cmp.Or(cmp.Compare(writes(b), writes(a)),
			cmp.Compare(b.l.Trace.Reads-b.s.Trace.Reads, a.l.Trace.Reads-a.s.Trace.Reads),
			cmp.Compare(b.l.Work.ScanRows-b.s.Work.ScanRows, a.l.Work.ScanRows-a.s.Work.ScanRows),
			cmp.Compare(b.l.Trace.DBTime, a.l.Trace.DBTime), cmp.Compare(a.key.Surface, b.key.Surface),
			cmp.Compare(a.key.Pattern, b.key.Pattern), cmp.Compare(a.key.Method, b.key.Method), cmp.Compare(a.key.Phase, b.key.Phase))
	})
	fmt.Fprintln(w, "### Route scaling sweep")
	fmt.Fprintln(w, "| Surface | Registration | Cache | Reads S/L | Writes S/L | Write transactions S/L | SQL rows S/L | Est. scan rows S/L | Est. SQLite sort rows S/L | DB time S/L | Verdict |")
	fmt.Fprintln(w, "|---|---|---|---:|---:|---:|---:|---:|---|")
	for _, row := range rows {
		a, b := row.s.Trace, row.l.Trace
		fmt.Fprintf(w, "| %s | %s %s | %s | %d/%d | %d/%d | %d/%d | %d/%d | %d/%d | %d/%d | %s / %s | %s |\n",
			row.key.Surface, row.key.Method, strings.ReplaceAll(row.key.Pattern, "|", "\\|"), row.key.Phase,
			a.Reads, b.Reads, a.Writes, b.Writes, a.WriteTransactions, b.WriteTransactions, a.Rows, b.Rows,
			row.s.Work.ScanRows, row.l.Work.ScanRows, row.s.Work.SortRows, row.l.Work.SortRows,
			a.DBTime.Round(time.Microsecond), b.DBTime.Round(time.Microsecond), strings.ReplaceAll(row.why, "|", "\\|"))
	}
	return failures
}
