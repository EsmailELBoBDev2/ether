package newznab

import "testing"

// The bare newznab guid attribute is kept beside <guid>, which many indexers
// fill with a details-page link; the release's GUID and id do not change.
func TestParseKeepsBareGUIDAttribute(t *testing.T) {
	const feed = `<?xml version="1.0"?><rss xmlns:newznab="http://www.newznab.com/DTD/2010/feeds/attributes/"><channel>
<item><title>A.2020.1080p.WEB-DL-G</title><guid isPermaLink="true">https://ix.example/details/abc123</guid>
<link>https://ix.example/getnzb/abc123.nzb</link><newznab:attr name="guid" value="abc123"/></item>
<item><title>B.2020.1080p.WEB-DL-G</title><guid isPermaLink="true">https://ix.example/details/def456</guid>
<link>https://ix.example/getnzb/def456.nzb</link></item>
<item><title>C.2020.1080p.WEB-DL-G</title><guid>ghi789</guid><link>https://ix.example/getnzb/ghi789.nzb</link></item>
</channel></rss>`
	rels, err := parseFeed([]byte(feed), "ix")
	if err != nil || len(rels) != 3 {
		t.Fatalf("parse %+v %v", rels, err)
	}
	want := []struct{ guid, attr string }{
		{"https://ix.example/details/abc123", "abc123"},
		{"https://ix.example/details/def456", ""},
		{"ghi789", ""},
	}
	for i, w := range want {
		if rels[i].GUID != w.guid || rels[i].GUIDAttr != w.attr || rels[i].ID != releaseID("ix", w.guid, "") {
			t.Fatalf("release %d %+v, want guid %q attr %q", i, rels[i], w.guid, w.attr)
		}
	}
}
