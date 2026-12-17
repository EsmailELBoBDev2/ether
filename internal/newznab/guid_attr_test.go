package newznab

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

const permalink = "https://ix.example/details/x"

// guidAttrCases are a feed item's <guid> and guid attribute, and the refetch
// id (GUIDAttr) the parser keeps: the attribute if it is a bare identifier,
// else a bare <guid>; never a link, path, credential or control character,
// and never the raw attribute that stands in for a missing <guid>.
var guidAttrCases = []struct {
	name, guid, attr, want string
}{
	{"bare id beside a permalink", permalink, "abc123", "abc123"},
	{"uuid", permalink, "0f8fad5b-d9cb-469f-a165-70867728950e", "0f8fad5b-d9cb-469f-a165-70867728950e"},
	{"padded id", permalink, "  pad345  ", "pad345"},
	{"permalink only", permalink, "", ""},
	{"bare guid element only", "ghi789", "", "ghi789"},
	{"unsafe attribute, bare element", "elem456", "https://ix.example/details/elem456", "elem456"},
	{"attribute only", "", "jkl012", "jkl012"},
	{"unsafe attribute only", "", "https://ix.example/details/x?apikey=ATTRKEY1", ""},
	{"link", permalink, "https://ix.example/details/mno", ""},
	{"magnet", permalink, "magnet:?xt=urn:btih:0123456789abcdef", ""},
	{"path", permalink, "details/pqr", ""},
	{"encoded path", permalink, "details%2Fstu", ""},
	{"backslash path", permalink, `details\vwx`, ""},
	{"query credential", permalink, "c1?apikey=ATTRKEY2", ""},
	{"named credential", permalink, "apikey=ATTRKEY3", ""},
	{"user info", permalink, "user:ATTRPASS4@host", ""},
	{"signed token", permalink, "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.c2lnbmVk", ""},
	{"own credential", permalink, "ether-admin-ATTRKEY5", ""},
	{"inner whitespace", permalink, "abc\tdef", ""},
	{"oversized", permalink, strings.Repeat("a", maxGUIDAttr+1), ""},
	{"longest kept", permalink, strings.Repeat("b", maxGUIDAttr), strings.Repeat("b", maxGUIDAttr)},
}

func xmlEscaped(s string) string {
	var b bytes.Buffer
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

// The refetch id follows one rule in every feed format; the release's GUID
// and id do not change.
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

type guidSecretCase struct {
	name, secret string
	cfg          config.Indexer
}

// guidSecretCases are clients with a configured secret of each kind the
// search cache tokenizes.
func guidSecretCases() []guidSecretCase {
	const apiKey, passkey, addonKey = "APIKEY0123456789abcdef", "PASSKEY0123456789", "ADDONKEY0123456789abcdef"
	return []guidSecretCase{
		{"api key", apiKey, config.Indexer{ID: "idx1", Name: "ix", URL: "https://ix.example", APIKey: apiKey, Enabled: true}},
		{"passkey setting", passkey, config.Indexer{ID: "idx2", Name: "ix", URL: "https://ix.example", SecretSettings: map[string]string{"passkey": passkey}, Enabled: true}},
		{"add-on credential", addonKey, config.Indexer{ID: "idx3", Name: "addon", Kind: config.IndexerKindStremio, URL: "https://addon.example/realdebrid=" + addonKey + "/manifest.json", Enabled: true}},
	}
}

// guidSecretReleases hold the secret as the whole refetch id and embedded in
// one, beside a plain id.
func guidSecretReleases(secret string) []core.Release {
	return []core.Release{
		{ID: "whole", Name: "A.2020.1080p-G", GUID: "whole", GUIDAttr: secret},
		{ID: "embedded", Name: "B.2020.1080p-G", GUID: "embedded", GUIDAttr: "id-" + secret + "-1"},
		{ID: "plain", Name: "C.2020.1080p-G", GUID: "plain", GUIDAttr: "plainid42"},
	}
}

func checkGUIDSecrets(t *testing.T, path, secret string, got []core.Release) {
	t.Helper()
	ids := map[string]string{}
	for _, r := range got {
		ids[r.GUID] = r.GUIDAttr
		if strings.Contains(r.GUIDAttr, secret) {
			t.Errorf("%s: secret handed out in %+v", path, r)
		}
	}
	if len(got) != 3 || ids["whole"] != "" || ids["embedded"] != "" || ids["plain"] != "plainid42" {
		t.Errorf("%s: refetch ids %v", path, ids)
	}
}

// Whichever way results leave a client (memory cache, a pending cache write,
// a hydrated cache row), a refetch id holding one of its configured secrets
// is dropped and a plain one is kept.
func TestRefetchIDNeverCarriesAConfiguredSecret(t *testing.T) {
	ctx := context.Background()
	for _, tc := range guidSecretCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Run("memory", func(t *testing.T) {
				c := New(tc.cfg, nil, Options{})
				c.cachePut(ctx, "k", guidSecretReleases(tc.secret))
				got, ok := c.cacheGet(ctx, "k")
				if !ok {
					t.Fatal("memory cache miss")
				}
				checkGUIDSecrets(t, "memory", tc.secret, got)
			})
			t.Run("pending", func(t *testing.T) {
				db, err := store.OpenPath(ctx, filepath.Join(t.TempDir(), "ether.db"))
				if err != nil {
					t.Fatal(err)
				}
				defer db.Close()
				c := New(tc.cfg, db, Options{})
				defer c.cacheWriter.close()
				tx, err := db.BeginTx(ctx, nil)
				if err != nil {
					t.Fatal(err)
				}
				// Hold the writer so the read is served from the pending write.
				if _, err := tx.ExecContext(ctx, `DELETE FROM newznab_cache WHERE cache_key='none'`); err != nil {
					t.Fatal(err)
				}
				c.cachePut(ctx, "k", guidSecretReleases(tc.secret))
				job := c.cacheWriter.lookup("k", c.now())
				got, ok := c.cacheGet(ctx, "k")
				_ = tx.Rollback()
				if job == nil || !ok {
					t.Fatalf("not served from a pending write: job %v ok %v", job != nil, ok)
				}
				checkGUIDSecrets(t, "pending", tc.secret, got)
			})
			t.Run("hydrated", func(t *testing.T) {
				// A row written without binding stores the secret as a token
				// and hydration puts it back; binding then drops it.
				raw, ok := encodeCached(tc.cfg, guidSecretReleases(tc.secret), nil)
				if !ok || strings.Contains(string(raw), tc.secret) {
					t.Fatalf("stored row ok=%v holds the secret: %s", ok, raw)
				}
				got, ok := New(tc.cfg, nil, Options{}).decodeCached(string(raw))
				if !ok {
					t.Fatal("row not decoded")
				}
				checkGUIDSecrets(t, "hydrated", tc.secret, got)
			})
		})
	}
	// A short secret clears an id equal to it but not one that only contains
	// it.
	short := config.Indexer{ID: "idx4", Name: "ix", URL: "https://ix.example", SecretSettings: map[string]string{"passkey": "pk42"}, Enabled: true}
	got := New(short, nil, Options{}).feedReleases([]core.Release{
		{ID: "equal", GUID: "equal", GUIDAttr: "pk42"},
		{ID: "contains", GUID: "contains", GUIDAttr: "abpk42cd"},
	})
	if got[0].GUIDAttr != "" || got[1].GUIDAttr != "abpk42cd" {
		t.Errorf("short secret: refetch ids %q and %q, want \"\" and \"abpk42cd\"", got[0].GUIDAttr, got[1].GUIDAttr)
	}
	if cacheableSearch([]core.Release{{ID: "n", GUIDAttr: "bad\x00guid"}}) {
		t.Fatal("a refetch id with NUL admitted to the cache")
	}
}

// A fresh feed search drops a guid attribute holding the indexer's API key or
// passkey, whole or embedded, also when the attribute stands in for <guid>,
// and keeps a plain one; the next search, answered from the cache, agrees.
func TestFreshSearchDropsSecretGUIDAttribute(t *testing.T) {
	ctx := context.Background()
	const apiKey, passkey = "APIKEY0123456789abcdef", "PASSKEY0123456789"
	items := []struct{ title, guid, attr, want string }{
		{"Whole.Key.1999.1080p.WEB-DL-G", permalink, apiKey, ""},
		{"Embedded.Key.1999.1080p.WEB-DL-G", permalink, "id-" + apiKey, ""},
		{"Passkey.1999.1080p.WEB-DL-G", permalink, passkey, ""},
		{"Attribute.Only.Key.1999.1080p.WEB-DL-G", "", apiKey, ""},
		{"Plain.1999.1080p.WEB-DL-G", permalink, "plainid42", "plainid42"},
	}
	var searches int
	mux := http.NewServeMux()
	mux.HandleFunc("/api", func(w http.ResponseWriter, r *http.Request) {
		base := "http://" + r.Host
		if r.URL.Query().Get("t") == "caps" {
			fmt.Fprint(w, loadFixture(t, "caps.xml", base))
			return
		}
		searches++
		var b strings.Builder
		b.WriteString(`<?xml version="1.0"?><rss xmlns:newznab="http://www.newznab.com/DTD/2010/feeds/attributes/"><channel>`)
		for i, it := range items {
			fmt.Fprintf(&b, `<item><title>%s</title>`, it.title)
			if it.guid != "" {
				fmt.Fprintf(&b, `<guid>%s/%d</guid>`, it.guid, i)
			}
			fmt.Fprintf(&b, `<link>%s/getnzb?id=%d</link><newznab:attr name="guid" value="%s"/><newznab:attr name="size" value="8000000000"/></item>`, base, i, it.attr)
		}
		b.WriteString(`</channel></rss>`)
		fmt.Fprint(w, b.String())
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	db, err := store.OpenMemory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cfg := config.Indexer{ID: "idx1", Name: "Fake", URL: srv.URL, APIKey: apiKey, SecretSettings: map[string]string{"passkey": passkey}, Enabled: true}
	req := core.SearchRequest{Type: core.TypeMovie, Title: "The Signal", Year: 1999}
	for _, pass := range []string{"fresh", "cached"} {
		m := NewManager(db, []config.Indexer{cfg}, Options{Vault: &testVault{}})
		got, err := m.Search(ctx, req)
		if err != nil {
			t.Fatal(err)
		}
		byTitle := map[string]core.Release{}
		for _, r := range got {
			byTitle[r.Name] = r
		}
		for _, it := range items {
			r, ok := byTitle[it.title]
			if !ok || r.GUIDAttr != it.want {
				t.Errorf("%s %s: refetch id %q, want %q (found %v)", pass, it.title, r.GUIDAttr, it.want, ok)
			}
		}
		if pass == "fresh" {
			waitSearchCache(t, m.opts.cacheWriter)
		}
	}
	if searches != 1 {
		t.Errorf("%d feed searches, want 1 (the second answered from the cache)", searches)
	}
}
