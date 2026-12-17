package newznab

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"strings"
	"testing"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
)

// guidAttrCases are guid attribute values and what GUIDAttr keeps of each: a
// bare identifier, never a link, path, credential or control character.
var guidAttrCases = []struct {
	name, guid, attr, want string
}{
	{"bare id beside a permalink", "https://ix.example/details/abc123", "abc123", "abc123"},
	{"uuid", "https://ix.example/details/u", "0f8fad5b-d9cb-469f-a165-70867728950e", "0f8fad5b-d9cb-469f-a165-70867728950e"},
	{"padded id", "https://ix.example/details/p", "  pad345  ", "pad345"},
	{"no attribute", "https://ix.example/details/def456", "", ""},
	{"bare guid element only", "ghi789", "", ""},
	{"attribute only", "", "jkl012", "jkl012"},
	{"unsafe attribute only", "", "https://ix.example/details/x?apikey=ATTRKEY1", ""},
	{"link", "mno", "https://ix.example/details/mno", ""},
	{"magnet", "mag", "magnet:?xt=urn:btih:0123456789abcdef", ""},
	{"path", "pqr", "details/pqr", ""},
	{"encoded path", "stu", "details%2Fstu", ""},
	{"backslash path", "vwx", `details\vwx`, ""},
	{"query credential", "c1", "c1?apikey=ATTRKEY2", ""},
	{"named credential", "c2", "apikey=ATTRKEY3", ""},
	{"user info", "c3", "user:ATTRPASS4@host", ""},
	{"signed token", "c4", "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.c2lnbmVk", ""},
	{"own credential", "c5", "ether-admin-ATTRKEY5", ""},
	{"inner whitespace", "c6", "abc\tdef", ""},
	{"oversized", "c7", strings.Repeat("a", maxGUIDAttr+1), ""},
	{"longest kept", "c8", strings.Repeat("b", maxGUIDAttr), strings.Repeat("b", maxGUIDAttr)},
}

func xmlEscaped(s string) string {
	var b bytes.Buffer
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

// The guid attribute is kept beside <guid> (often a details-page link) only
// as a bare identifier, in every feed format; the release's GUID and id do
// not change.
func TestParseKeepsBareGUIDAttribute(t *testing.T) {
	item := func(ns string, i int, guid, attr string) string {
		s := fmt.Sprintf(`<item><title>R%d.2020.1080p.WEB-DL-G</title>`, i)
		if guid != "" {
			s += `<guid>` + xmlEscaped(guid) + `</guid>`
		}
		s += fmt.Sprintf(`<link>https://ix.example/getnzb/%d.nzb</link>`, i)
		if attr != "" {
			s += `<` + ns + `:attr name="guid" value="` + xmlEscaped(attr) + `"/>`
		}
		return s + `</item>`
	}
	xmlFeed := func(ns string) []byte {
		var b strings.Builder
		b.WriteString(`<?xml version="1.0"?><rss xmlns:newznab="http://www.newznab.com/DTD/2010/feeds/attributes/" xmlns:torznab="http://torznab.com/schemas/2015/feed"><channel>`)
		for i, c := range guidAttrCases {
			b.WriteString(item(ns, i, c.guid, c.attr))
		}
		b.WriteString(`</channel></rss>`)
		return []byte(b.String())
	}
	jsonFeed := func() []byte {
		items := make([]map[string]any, 0, len(guidAttrCases))
		for i, c := range guidAttrCases {
			it := map[string]any{"title": fmt.Sprintf("R%d.2020.1080p.WEB-DL-G", i), "link": fmt.Sprintf("https://ix.example/getnzb/%d.nzb", i)}
			if c.guid != "" {
				it["guid"] = c.guid
			}
			if c.attr != "" {
				it["attr"] = []any{map[string]any{"@attributes": map[string]any{"name": "guid", "value": c.attr}}}
			}
			items = append(items, it)
		}
		raw, _ := json.Marshal(map[string]any{"rss": map[string]any{"channel": map[string]any{"item": items}}})
		return raw
	}
	for _, feed := range []struct {
		name  string
		parse func() ([]core.Release, error)
	}{
		{"newznab xml", func() ([]core.Release, error) { return parseFeed(xmlFeed("newznab"), "ix") }},
		{"torznab xml", func() ([]core.Release, error) { return parseFeed(xmlFeed("torznab"), "ix") }},
		{"json", func() ([]core.Release, error) { return parseFeed(jsonFeed(), "ix") }},
		{"streamed xml", func() ([]core.Release, error) {
			var arrived []core.Release
			_, err := parseXMLStream(bytes.NewReader(xmlFeed("newznab")), "ix", func(r []core.Release) { arrived = append(arrived, r...) })
			return arrived, err
		}},
	} {
		t.Run(feed.name, func(t *testing.T) {
			rels, err := feed.parse()
			if err != nil || len(rels) != len(guidAttrCases) {
				t.Fatalf("parse %d releases, err %v", len(rels), err)
			}
			for i, c := range guidAttrCases {
				guid := c.guid
				if guid == "" {
					guid = c.attr
				}
				got := rels[i]
				if got.GUIDAttr != c.want {
					t.Errorf("%s: GUIDAttr %q, want %q", c.name, got.GUIDAttr, c.want)
				}
				if strings.TrimSpace(got.GUID) != strings.TrimSpace(guid) || got.ID != releaseID("ix", got.GUID, "") {
					t.Errorf("%s: GUID %q id %q changed (want GUID %q)", c.name, got.GUID, got.ID, guid)
				}
			}
		})
	}
}

// A guid attribute rides in the search cache like the other link fields: a
// configured secret in it is stored as a token and put back on read.
func TestCachedGUIDAttributeHoldsNoSecret(t *testing.T) {
	const apiKey, passkey, addonKey = "APIKEY0123456789abcdef", "PASSKEY0123456789", "ADDONKEY0123456789abcdef"
	for _, tc := range []struct {
		name, secret string
		cfg          config.Indexer
	}{
		{"api key", apiKey, config.Indexer{ID: "idx1", URL: "https://ix.example", APIKey: apiKey}},
		{"secret setting", passkey, config.Indexer{ID: "idx2", URL: "https://ix.example", SecretSettings: map[string]string{"passkey": passkey}}},
		{"addon install path", addonKey, config.Indexer{ID: "idx3", Kind: config.IndexerKindStremio, URL: "https://addon.example/realdebrid=" + addonKey + "/manifest.json"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := New(tc.cfg, nil, Options{})
			rels := []core.Release{{ID: "a", Name: "A.2020.1080p-G", GUID: "a", GUIDAttr: tc.secret}, {ID: "b", Name: "B.2020.1080p-G", GUID: "b", GUIDAttr: "b-" + tc.secret}}
			raw, ok := encodeCached(tc.cfg, rels, nil)
			if !ok {
				t.Fatal("not cacheable")
			}
			if unpacked := string(raw); strings.Contains(unpacked, tc.secret) {
				t.Fatalf("stored results hold the secret: %s", unpacked)
			}
			got, ok := c.decodeCached(string(raw))
			if !ok || len(got) != 2 || got[0].GUIDAttr != rels[0].GUIDAttr || got[1].GUIDAttr != rels[1].GUIDAttr {
				t.Fatalf("hydrated %+v ok=%v", got, ok)
			}
		})
	}
	if cacheableSearch([]core.Release{{ID: "n", GUIDAttr: "bad\x00guid"}}) {
		t.Fatal("a guid attribute with NUL admitted to the cache")
	}
}
