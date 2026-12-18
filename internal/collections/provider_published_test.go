package collections

import (
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/homepublish"
	"github.com/braedonsaunders/ether/internal/store"
)

func TestProviderPublicationFollowsResolvedRegion(t *testing.T) {
	ctx := t.Context()
	now := time.Unix(1234, 0)
	region := "ca"
	svc := &Service{db: store.OpenTest(t), now: func() time.Time { return now },
		catCfg: func() config.Catalog { return config.Catalog{Region: region} }}
	spec := core.CollectionSpec{ID: "21", MediaType: MediaMovie, Match: MatchAll}
	r := &rule{field: "watchProvider"}
	title := core.MovieKey(1)
	fingerprint := providerRuleFingerprint(spec, svc.region(r.region))
	if _, err := homepublish.Publish(ctx, svc.db, providerOutputKind, "21:0", now,
		providerOutput{Fingerprint: fingerprint, Keys: map[core.RatingKey]bool{title: true}}); err != nil {
		t.Fatal(err)
	}
	if keys, have := svc.publishedProviderSet(ctx, spec, 0, r, true, nil); !have || !keys[title] {
		t.Fatalf("region %s could not serve publication: %v, %t", region, keys, have)
	}
	region = "gb"
	if _, have := svc.publishedProviderSet(ctx, spec, 0, r, true, nil); have {
		t.Fatal("a regionless rule reused a publication from the former default region")
	}
	r.region = "ca"
	if keys, have := svc.publishedProviderSet(ctx, spec, 0, r, true, nil); !have || !keys[title] {
		t.Fatalf("explicit region did not retain its publication: %v, %t", keys, have)
	}
}
