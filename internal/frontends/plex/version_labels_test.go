package plex

import (
	"encoding/json"
	"encoding/xml"
	"net/http"
	"testing"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontends/plex/model"
)

func TestPlexPickerDisambiguatesBareMKVVersions(t *testing.T) {
	for _, client := range []struct {
		product, platform string
		slots             bool
	}{
		{"Plex Web", "", false},
		{"Plezy", "macOS", true},
	} {
		t.Run(client.product, func(t *testing.T) {
			f, _ := newVariantPlaybackFixture(t)
			auto := mkVariant("auto", "Auto / Best for Device", "", true, 2160, "hevc", "ac3", true, 8000)
			web := mkVariant("web", "MKV", "", false, 2160, "hevc", "ac3", true, 8000)
			web.Release.Name = "Fight.Club.1999.2160p.DV.WEB-DL-Garden.mkv"
			web.Release.Info.Languages = []string{"en"}
			web.Release.Size = 5 << 30
			disc := mkVariant("disc", "", "", false, 2160, "hevc", "ac3", false, 8000)
			disc.Release.Name = "Fight.Club.1999.2160p.HDR10.BluRay-Bridge.mkv"
			disc.Release.Info.Languages = []string{"fr"}
			disc.Release.Size = 12 << 30
			named := mkVariant("named", "Custom copy", "", false, 720, "h264", "aac", false, 2000)
			plan := map[core.RatingKey][]core.ReleaseVariant{fightClub.Key: {auto, web, disc, named}}
			if client.slots {
				f.srv.setVariants(&listSlotVariants{byKey: plan})
			} else {
				f.resolver.byKey = plan
			}

			path := "/library/metadata/" + fightClub.Key.String()
			headers := []string{"X-Plex-Product", client.product, "X-Plex-Platform", client.platform}
			type row struct {
				ID           int64  `xml:"id,attr" json:"id"`
				Title        string `xml:"title,attr" json:"title"`
				DisplayTitle string `xml:"displayTitle,attr" json:"displayTitle"`
				Part         []struct {
					ID  int64  `xml:"id,attr" json:"id"`
					Key string `xml:"key,attr" json:"key"`
				} `xml:"Part" json:"Part"`
			}
			xmlRec := f.get(t, path, headers...)
			var xmlBody struct {
				Media []row `xml:"Video>Media"`
			}
			if err := xml.Unmarshal(xmlRec.Body.Bytes(), &xmlBody); err != nil || xmlRec.Code != http.StatusOK {
				t.Fatalf("XML version menu = %d, %v, %s", xmlRec.Code, err, xmlRec.Body)
			}
			jsonRec := f.get(t, path, append(headers, "Accept", "application/json")...)
			var jsonBody struct {
				MediaContainer struct {
					Metadata []struct{ Media []row }
				}
			}
			if err := json.Unmarshal(jsonRec.Body.Bytes(), &jsonBody); err != nil || jsonRec.Code != http.StatusOK || len(jsonBody.MediaContainer.Metadata) != 1 {
				t.Fatalf("JSON version menu = %d, %v, %s", jsonRec.Code, err, jsonRec.Body)
			}
			want := []string{
				"Auto / Best for Device",
				"MKV · WEB-DL · Dolby Vision · English · 5.0 GB · Garden",
				"MKV · Blu-ray · HDR10 · French · 12.0 GB · Bridge",
				"Custom copy",
			}
			jsonRows := jsonBody.MediaContainer.Metadata[0].Media
			if len(xmlBody.Media) != len(want) || len(jsonRows) != len(want) {
				t.Fatalf("expected %d versions, got XML %d and JSON %d", len(want), len(xmlBody.Media), len(jsonRows))
			}
			for i, label := range want {
				x, j := xmlBody.Media[i], jsonRows[i]
				if x.Title != label || j.Title != label || x.DisplayTitle != j.DisplayTitle || (i == 1 || i == 2) && x.DisplayTitle != label {
					t.Errorf("version %d got XML %q/%q and JSON %q/%q, want %q", i, x.Title, x.DisplayTitle, j.Title, j.DisplayTitle, label)
				}
				if x.ID == 0 || x.ID != j.ID || len(x.Part) != 1 || len(j.Part) != 1 || x.Part[0] != j.Part[0] || x.Part[0].ID != x.ID || x.Part[0].Key == "" {
					t.Errorf("version %d lost its Media or Part identity: XML %+v JSON %+v", i, x, j)
				}
			}
		})
	}
}

func TestBareMKVVersionLabelsUseOnlyDistinguishingFacts(t *testing.T) {
	version := core.ReleaseVariant{
		Release: core.Release{Info: core.ReleaseInfo{Source: core.SourceWEBDL, Languages: []string{"en"}}, Size: 5 << 30},
		Info:    core.MediaInfo{Estimated: true},
	}
	for _, tc := range []struct {
		name         string
		otherTitle   string
		firstGroup   string
		secondGroup  string
		firstIndexer string
		want         [2]string
	}{
		{name: "one bare label", otherTitle: "Custom", want: [2]string{"MKV", "Custom"}},
		{name: "groups differ", otherTitle: "MKV", firstGroup: "Garden", secondGroup: "Bridge", want: [2]string{"MKV · Garden", "MKV · Bridge"}},
		{name: "same facts", otherTitle: "MKV", want: [2]string{"MKV", "MKV · Version 2"}},
		{name: "indexer and locator", otherTitle: "MKV", firstGroup: "IndexerName", secondGroup: "http://invalid", firstIndexer: "indexername", want: [2]string{"MKV", "MKV · Version 2"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			media := []model.Media{
				{Container: "mkv", Extra: []model.Attr{model.A("title", "MKV")}},
				{Container: "mkv", Extra: []model.Attr{model.A("title", tc.otherTitle)}},
			}
			first, second := version, version
			first.Release.Indexer, first.Release.Info.Group = tc.firstIndexer, tc.firstGroup
			second.Release.Info.Group = tc.secondGroup
			rows := collectBareMKVVersion(nil, 0, &media[0], first)
			rows = collectBareMKVVersion(rows, 1, &media[1], second)
			distinguishBareMKVVersions(media, rows)
			for i, want := range tc.want {
				if got := media[i].Extra[0].Value; got != want {
					t.Errorf("Media[%d] title = %q, want %q", i, got, want)
				}
			}
		})
	}
}
