package animemap

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

// The secondary feed supplies unrelated mappings even when the primary
// feed contains no usable records.
const unmappedPrimary = `[{"type":"TV","anilist_id":301,"anidb_id":401}]`
const secondaryMappings = `<anime-list>
<anime anidbid="901" tvdbid="19000" defaulttvdbseason="1" tmdbtv="9000" tmdbseason="1"><name>Unrelated</name></anime>
</anime-list>`

func noPrimaryService(dir string, now *time.Time) *Service {
	return New(Options{
		URL: "https://map.invalid/primary", AnimeListsURL: "https://map.invalid/xml",
		CacheDir: dir, TTL: 24 * time.Hour, Now: func() time.Time { return *now },
		Client: &http.Client{Transport: mapTransport(func(r *http.Request) (*http.Response, error) {
			body := unmappedPrimary
			if r.URL.Path == "/xml" {
				body = secondaryMappings
			}
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
		})},
	})
}

func requireUnconfirmed(t *testing.T, s *Service) {
	t.Helper()
	ctx, cov := core.WithSearchCoverage(core.WithKeptBackground(t.Context()))
	_, _, ok, err := s.Lookup(ctx, ep(1000, 1, 1, 1), AniList)
	if ok || err == nil || !cov.MissingEvidence() || s.KeepGeneration() != 0 {
		t.Fatal(ok, err, cov.MissingEvidence(), s.KeepGeneration())
	}
}

func TestKeepRequiresPrimaryMappings(t *testing.T) {
	now := time.Unix(1800000000, 0)

	requireUnconfirmed(t, noPrimaryService(t.TempDir(), &now))
	dir := t.TempDir()
	s := noPrimaryService(dir, &now)
	if _, _, _, err := s.Lookup(core.WithExplicitPlay(t.Context()), ep(9000, 1, 1, 1), AniList); err != nil {
		t.Fatal(err)
	}
	if idx := s.idx.Load(); idx == nil || hasPrimaryMappings(idx) || idx.asOf.IsZero() {
		t.Fatal("expected a dated secondary-only snapshot")
	}
	requireUnconfirmed(t, s)
	requireUnconfirmed(t, noPrimaryService(dir, &now))
}
