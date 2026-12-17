package app

import (
	"testing"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
	"github.com/braedonsaunders/ether/internal/usenet"
	"github.com/braedonsaunders/ether/internal/vault"
)

// A missing article seen mid-play marks the record Dead on the configured
// providers, prefixed as unproven; an ordinary store keeps it until the
// providers change.
func TestMissingArticleMidPlayIsTiedToTheProviders(t *testing.T) {
	ctx := t.Context()
	v, err := vault.Open(ctx, vault.Options{Dir: t.TempDir(), DB: store.OpenTest(t)})
	if err != nil {
		t.Fatal(err)
	}
	providers := []config.UsenetProvider{{ID: "a", Host: "127.0.0.1", Port: 1, Enabled: true, Connections: 1}}
	a := &App{vault: v, fetcher: usenet.New(providers, usenet.Options{})}
	defer a.fetcher.Close()
	a.syncProviderScope()
	nzb := []byte(`<nzb><file subject="Movie.2020.1080p.WEB-DL.mkv" poster="A"><groups><group>g</group></groups><segments><segment bytes="500" number="1">m1@x</segment></segments></file></nzb>`)
	put := func(indexer string) vault.Key {
		k, err := v.Put(ctx, vault.PutRequest{NZB: nzb, Release: core.Release{IndexerID: indexer, ID: indexer + "-rel", Name: "Movie.2020.1080p.WEB-DL"}})
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	k := put("idx1")
	a.vaultStreamOptions(config.Config{}).OnMissing(vaultStreamPrefix + string(k))
	scope, _ := a.fetcher.Scope()
	if o, err := v.(vault.OutcomeReader).Outcome(ctx, k); err != nil || o.Health != vault.HealthDead || o.Scope != vault.PlaybackScopePrefix+scope {
		t.Fatalf("after a missing article: %+v (%v)", o, err)
	}
	put("idx2")
	if o, _ := v.(vault.OutcomeReader).Outcome(ctx, k); o.Health != vault.HealthDead {
		t.Fatalf("another indexer's store cleared it: %+v", o)
	}
	providers[0].Host = "127.0.0.2"
	a.fetcher.Update(providers)
	a.syncProviderScope()
	put("idx3")
	if o, _ := v.(vault.OutcomeReader).Outcome(ctx, k); o.Health != vault.HealthUnknown || o.Scope != "" {
		t.Fatalf("a store after a provider change kept it: %+v", o)
	}
}
