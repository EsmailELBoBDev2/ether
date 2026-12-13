package plex

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"

	"github.com/braedonsaunders/ether/internal/conform"
)

// Protocol implements the Plex conformance dialect.
type Protocol struct{}

var _ conform.Protocol = Protocol{}

func (Protocol) Clients() map[string]conform.Client { return Clients() }
func (Protocol) Corpus(string) []conform.Request    { return Corpus() }
func (Protocol) Formats() []bool                    { return []bool{false, true} }
func (Protocol) Discover(ctx context.Context, c *http.Client, base, token, profile string, align *conform.DiscoveredIDs) conform.DiscoveredIDs {
	return Discover(ctx, c, base, token, profile, align)
}
func (Protocol) Fetch(ctx context.Context, c *http.Client, base, token string, r conform.Request, profile string, vars map[string]string, jsonMode bool) (conform.Response, error) {
	return Fetch(ctx, c, base, token, r, profile, vars, jsonMode)
}
func (Protocol) FixtureName(profile string, r conform.Request, jsonMode bool) string {
	return conform.FixtureName(profile, r.Path, jsonMode)
}
func (Protocol) Compare(a, b conform.Response) conform.Report { return Compare(a, b) }

func (Protocol) Redact(r conform.Response) conform.Response { return r }

func (Protocol) IgnorePaths() []string { return nil }

// Compare preserves the Plex-specific response header contract and
// promotes load-bearing value mismatches (including hub #order) to
// blocking. Shared Compare leaves KindValue informational so other
// dialects are not gated on this list.
func Compare(a, b conform.Response) conform.Report {
	headers := []string{"Content-Type", "X-Plex-Protocol", "Access-Control-Allow-Origin", "Access-Control-Allow-Headers", "Access-Control-Allow-Methods"}
	r := conform.CompareHeaders(a, b, headers)
	if !slices.ContainsFunc(r.Differences, func(d conform.Difference) bool { return d.Kind == conform.KindParse }) {
		r.Differences = append(r.Differences, hubDiffs(a.Body, b.Body, r.Differences)...)
	}
	for i := range r.Differences {
		r.Differences[i].Blocking = plexBlocking(r.Differences[i])
	}
	return r
}

func plexBlocking(d conform.Difference) bool {
	if d.Kind != conform.KindValue {
		return true
	}
	if strings.HasSuffix(d.Path, "#order") {
		return strings.Contains(d.Path, "/Hub")
	}
	return conform.LoadBearing(d.Path)
}

type hubOccurrence struct {
	id   string
	body []byte
}

func hubDiffs(ref, tgt []byte, shared []conform.Difference) []conform.Difference {
	a, b := extractHubs(ref), extractHubs(tgt)
	paths := make([]string, 0, len(a)+len(b))
	for path := range a {
		paths = append(paths, path)
	}
	for path := range b {
		if _, ok := a[path]; !ok {
			paths = append(paths, path)
		}
	}
	sort.Strings(paths)

	// The shared report already covers differences visible across all hubs.
	type fieldDifference struct{ path, kind string }
	reported := make(map[fieldDifference]bool, len(shared))
	for _, d := range shared {
		reported[fieldDifference{d.Path, d.Kind}] = true
	}
	var out []conform.Difference
	for _, path := range paths {
		left, right := a[path], b[path]
		refIDs, tgtIDs := hubIDs(left), hubIDs(right)
		if !slices.Equal(refIDs, tgtIDs) {
			out = append(out, conform.Difference{
				Path: path + "/#order", Kind: conform.KindValue,
				Reference: strings.Join(refIDs, ","), Target: strings.Join(tgtIDs, ","),
				Count: len(left), Reason: "hub identifier order and count",
			})
		}
		targets := make(map[string][][]byte)
		for _, hub := range right {
			targets[hub.id] = append(targets[hub.id], hub.body)
		}
		occurrences := make(map[string]int)
		for _, hub := range left {
			index := occurrences[hub.id]
			occurrences[hub.id]++
			matches := targets[hub.id]
			if index >= len(matches) {
				continue
			}
			sub := conform.CompareHeaders(conform.Response{Body: hub.body}, conform.Response{Body: matches[index]}, nil)
			for _, d := range sub.Differences {
				// Hub fields describe the row itself. Its catalogue items
				// are already compared by shape in the shared report.
				field := d.Path[strings.LastIndex(d.Path, "/")+1:]
				if d.Path != "/Hub/"+field && d.Path != "$/"+field {
					continue
				}
				d.Path = path + "/" + field
				if !conform.LoadBearing(d.Path) || reported[fieldDifference{d.Path, d.Kind}] {
					continue
				}
				d.Reason = fmt.Sprintf("hub %q, occurrence %d", hub.id, index+1)
				out = append(out, d)
			}
		}
	}
	return out
}

func hubIDs(hubs []hubOccurrence) []string {
	ids := make([]string, 0, len(hubs))
	for _, hub := range hubs {
		ids = append(ids, hub.id)
	}
	return ids
}

func extractHubs(body []byte) map[string][]hubOccurrence {
	t := bytes.TrimSpace(bytes.TrimPrefix(body, []byte("\xef\xbb\xbf")))
	if len(t) == 0 {
		return nil
	}
	hubs := make(map[string][]hubOccurrence)
	switch t[0] {
	case '{', '[':
		if root, err := conform.DecodeJSON(t); err == nil {
			walkJSONHubs(hubs, "$", root)
		}
	case '<':
		type frame struct {
			path, id string
			start    int64
		}
		var stack []frame
		dec := xml.NewDecoder(bytes.NewReader(t))
		for {
			start := dec.InputOffset()
			tok, err := dec.Token()
			if err != nil {
				break
			}
			switch x := tok.(type) {
			case xml.StartElement:
				f := frame{path: "/" + x.Name.Local, start: start}
				if len(stack) > 0 {
					f.path = stack[len(stack)-1].path + f.path
				}
				if x.Name.Local == "Hub" {
					for _, attr := range x.Attr {
						if attr.Name.Local == "hubIdentifier" && attr.Name.Space == "" {
							f.id = attr.Value
							break
						}
					}
				}
				stack = append(stack, f)
			case xml.EndElement:
				f := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				if f.id != "" {
					hubs[f.path] = append(hubs[f.path], hubOccurrence{f.id, t[f.start:dec.InputOffset()]})
				}
			}
		}
	}
	return hubs
}

func walkJSONHubs(hubs map[string][]hubOccurrence, path string, value any) {
	switch node := value.(type) {
	case map[string]any:
		for key, child := range node {
			childPath := path + "/" + key
			if key == "Hub" || key == "Hubs" {
				items, _ := child.([]any)
				for _, item := range items {
					fields, _ := item.(map[string]any)
					if id, _ := fields["hubIdentifier"].(string); id != "" {
						body, err := json.Marshal(fields)
						if err == nil {
							hubs[childPath+"[]"] = append(hubs[childPath+"[]"], hubOccurrence{id, body})
						}
					}
				}
			}
			walkJSONHubs(hubs, childPath, child)
		}
	case []any:
		for _, item := range node {
			walkJSONHubs(hubs, path+"[]", item)
		}
	}
}
