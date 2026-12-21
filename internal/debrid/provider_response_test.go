package debrid

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/store"
)

const responseCanary = "secret-canary+test/hidden"

func TestProviderAccountCredentialEcho(t *testing.T) {
	for _, kind := range config.DebridKinds {
		t.Run(kind, func(t *testing.T) {
			var logs bytes.Buffer
			keyOnWire := url.QueryEscape(responseCanary)
			client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				body := obsAccounts[r.URL.Path]
				switch kind {
				case config.DebridPremiumize:
					body = `{"status":"success","customer_id":"owner"}`
				case config.DebridDebridge:
					body = `{"customer_id":"owner","byo_upstreams":[{"label":"owner","enabled":true,"cooldown":true},{"label":"ready","enabled":true}]}`
				case config.DebridEasyDebrid, config.DebridDebrider:
					body = `{"id":"owner"}`
				}
				if body == "" {
					t.Errorf("missing account fixture for %s", r.URL.Path)
				}
				body = strings.ReplaceAll(body, "owner", keyOnWire)
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
			})}
			cfg := config.DebridProvider{ID: "account", Kind: kind, Enabled: true, APIKey: responseCanary, BaseURL: "https://api.example"}
			svc := NewService(config.Debrid{Providers: []config.DebridProvider{cfg}}, Options{
				Logger:          slog.New(slog.NewTextHandler(&logs, nil)),
				ProviderOptions: ProviderOptions{BaseURL: "https://api.example", HTTPClient: client},
			})
			defer svc.Close()
			err := svc.Test(t.Context(), cfg)
			if !errors.Is(err, errProviderCredentialEcho) {
				t.Fatalf("unsafe account metadata was accepted or given the wrong classification")
			}
			status, err := json.Marshal(svc.Status())
			if err != nil {
				t.Fatal(err)
			}
			if providerCredentialEcho(responseCanary, logs.String()+string(status)) {
				t.Fatal("account credential appeared in logs or status")
			}
		})
	}
}

type credentialLinkProvider struct {
	Provider
	link DirectLink
	err  error
}

func (p *credentialLinkProvider) Link(context.Context, Handle) (DirectLink, error) {
	return p.link, p.err
}

func TestProviderLinkCredentialEcho(t *testing.T) {
	for _, kind := range config.DebridKinds {
		t.Run(kind, func(t *testing.T) {
			cfg := config.DebridProvider{Kind: kind, APIKey: responseCanary, BaseURL: "https://api.example"}
			p, err := NewProvider(cfg, ProviderOptions{})
			if err != nil {
				t.Fatal(err)
			}
			fake := &credentialLinkProvider{Provider: p}
			e := newEntry(cfg, 1)
			e.p = fake
			for _, raw := range []string{
				"https://cdn.example/stream?" + url.Values{"signed": {responseCanary}}.Encode(),
				"https://cdn.example/" + url.PathEscape(responseCanary) + "/stream",
			} {
				fake.link = DirectLink{URL: raw, Size: 1234}
				dl, err := e.link(t.Context(), Handle{})
				if !errors.Is(err, errProviderCredentialEcho) || dl.URL != "" {
					t.Fatal("provider link carrying the configured credential crossed the playback boundary")
				}
			}
			fake.link = DirectLink{URL: "https://cdn.example/stream?signed=unrelated", Size: 1234}
			if dl, err := e.link(t.Context(), Handle{}); err != nil || dl != fake.link {
				t.Fatal("unrelated stream signature was refused or modified")
			}
			fake.link = DirectLink{}
			fake.err = fmt.Errorf("echo %%73%s: %w", url.QueryEscape(responseCanary[1:]), ErrRateLimited)
			if _, err = e.link(t.Context(), Handle{}); !errors.Is(err, ErrRateLimited) || providerCredentialEcho(responseCanary, err.Error()) {
				t.Fatal("typed provider error lost classification or exposed its credential")
			}
		})
	}
}

func TestProviderMediaCredentialEchoCannotCrossRedirect(t *testing.T) {
	for _, kind := range config.DebridKinds {
		if kind == config.DebridDebrider {
			// Covered by TestDebriderRefusesCredentialInRedirectTarget and
			// the real Debrider relay path's contract test.
			continue
		}
		t.Run(kind, func(t *testing.T) {
			key := url.QueryEscape(responseCanary)
			calls := 0
			hc := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				calls++
				if r.URL.Host != "initial.example" || providerCredentialEcho(responseCanary, r.URL.String()) {
					t.Fatal("media request reached an unsafe destination")
				}
				return &http.Response{StatusCode: http.StatusFound, Body: http.NoBody, Request: r,
					Header: http.Header{"Location": {"https://cdn.example/file?forwarded=" + key}}}, nil
			})}
			e := NewEngine(nil, EngineOptions{HTTPClient: hc, HedgeClient: hc})
			defer e.Close()
			ctx := context.WithValue(t.Context(), providerMediaKey{}, mediaRoute{key: kind})
			ctx = context.WithValue(ctx, providerMediaCredentialKey{}, responseCanary)
			for _, raw := range []string{"https://initial.example/file?token=" + key, "https://initial.example/file"} {
				req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
				if err != nil {
					t.Fatal("media fixture could not construct request")
				}
				resp, err := e.doMediaRequest(hc, req)
				if strings.Contains(raw, "?") {
					if !errors.Is(err, errProviderCredentialEcho) {
						t.Fatal("initial request containing credential was not refused")
					}
				} else if err != nil || resp.StatusCode != http.StatusFound {
					t.Fatal("media credential redirect did not stop on the source origin")
				} else {
					resp.Body.Close()
				}
			}
			if calls != 1 {
				t.Fatalf("media sent %d requests, want one credential-free initial request", calls)
			}
		})
	}
}

func TestCachedPlaybackRenewalRequiresExactPath(t *testing.T) {
	p := Payload{Path: "Feature/Movie.mkv", Size: 8192}
	siblings := []File{{Path: "Sample/Movie.mkv", Size: p.Size}, {Path: "Bonus/Movie.mkv", Size: p.Size}}
	match := File{Path: p.Path, Size: p.Size}
	for _, pair := range [][2]string{
		{config.DebridEasyDebrid, config.DebridPremiumize},
		{config.DebridDebrider, config.DebridPremiumize},
		{config.DebridPremiumize, config.DebridEasyDebrid},
		{config.DebridPremiumize, config.DebridDebrider},
	} {
		p.Kind = pair[0]
		choose := renewalFile(p, pair[1])
		if _, err := choose(siblings); !errors.Is(err, errFileMissing) {
			t.Errorf("%s to %s accepted a sibling path: %v", pair[0], pair[1], err)
		}
		if f, err := choose(append(siblings, match)); err != nil || f.Path != p.Path {
			t.Errorf("%s to %s missed the exact path: %+v %v", pair[0], pair[1], f, err)
		}
		if _, err := choose([]File{match, match}); !errors.Is(err, errFileMissing) {
			t.Errorf("%s to %s accepted duplicate exact paths: %v", pair[0], pair[1], err)
		}
	}
	if _, err := sameFile(p)(siblings); !errors.Is(err, errFileMissing) {
		t.Errorf("legacy renewal picked an ambiguous basename: %v", err)
	}
}

func TestProviderClaimCredentialEchoDoesNotGrantOwnership(t *testing.T) {
	db := store.OpenTest(t)
	cfg := config.DebridProvider{ID: "account", Kind: config.DebridAllDebrid, Enabled: true, APIKey: responseCanary}
	client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		t.Error("an unsafe receipt attempted a provider request")
		return nil, errors.New("network blocked in fixture")
	})}
	svc := NewService(config.Debrid{Providers: []config.DebridProvider{cfg}}, Options{
		DB: db, ProviderOptions: ProviderOptions{HTTPClient: client},
	})
	t.Cleanup(svc.Close)
	e := svc.active()[0]
	claim := svc.claimScope(e, testHash, false, true).begin()
	claim.send(t.Context())
	claim.ack(claimAnswer{itemID: url.QueryEscape(responseCanary), itemKind: itemTorrent,
		origin: originCreated, proof: proofStrong})
	svc.Close()
	var state, id, proof, evidence string
	if err := db.QueryRow(`SELECT state, item_id, proof, evidence FROM debrid_claims WHERE claim_id=?`, claim.id).
		Scan(&state, &id, &proof, &evidence); err != nil {
		t.Fatal(err)
	}
	if state != claimUnclear || id != "" || proof == proofStrong || providerCredentialEcho(responseCanary, evidence) {
		t.Fatal("unsafe receipt persisted or granted ownership")
	}
}
