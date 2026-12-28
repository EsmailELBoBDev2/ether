package debrid

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/config"
)

func TestPassingOffcloudIPBlockDoesNotCondemnPack(t *testing.T) {
	ctx := context.Background()
	p := &accountPacer{}
	at := time.Unix(1000, 0)
	now := func() time.Time { return at }
	req := AcquireRequest{InfoHash: "0123456789012345678901234567890123456789", CachedOnly: true}
	_, err := p.acquireLocked(ctx, req, now, func(context.Context, AcquireRequest) (*Acquired, error) {
		return nil, ocClassify(403, ocError{Error: "Your IP address is temporarily blocked"})
	})
	if err == nil {
		t.Fatal("expected the first request to fail")
	}
	at = at.Add(6 * 24 * time.Hour)
	asked := false
	_, err = p.acquireLocked(ctx, req, now, func(context.Context, AcquireRequest) (*Acquired, error) {
		asked = true
		return nil, context.Canceled
	})
	if !asked {
		t.Fatalf("six days later provider not asked: %v", err)
	}
}

func TestPassingFileRefusalDoesNotDisableDebridAccount(t *testing.T) {
	const msg = "Access to this file is forbidden"
	for name, err := range map[string]error{
		"RealDebrid": (&realDebrid{}).classify(403, rdError{Error: msg}),
		"AllDebrid":  adError(403, "", msg),
		"DebridLink": dlClassify(403, dlEnvelope{Desc: msg}),
		"Offcloud":   ocClassify(403, ocError{Error: msg}),
		"TorBox":     (&torBox{}).classify(403, tbEnvelope{Detail: msg}),
		"Torrin":     torrinStatusError(403, msg),
	} {
		t.Run(name, func(t *testing.T) {
			e := &entry{}
			e.cfg.Store(&config.DebridProvider{ID: name})
			now := time.Unix(1000, 0)
			e.observe(now, err)
			if got := e.blocked(now.Add(14 * time.Minute)); got != nil {
				t.Fatalf("unrelated request still blocked: %v", got)
			}
		})
	}
}

func TestPassingDebridgeQuotaWithdrawnByAccount(t *testing.T) {
	now := time.Date(2026, 12, 2, 1, 0, 0, 0, time.UTC)
	streams := 0
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		status, body := 200, `{"byte_cap_per_month":1000,"limit_used":0.2,"byo_upstreams":[{"enabled":true}]}`
		if r.URL.Path == "/v1/streams" {
			streams++
			if streams == 1 {
				status, body = 403, `{"error":"quota_exceeded"}`
			} else {
				body = "{}"
			}
		}
		return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	})}
	p := newDebridge(testKey, ProviderOptions{BaseURL: "https://provider.invalid", Now: func() time.Time { return now }, HTTPClient: client, paces: &accountPaces{}})
	ctx := context.Background()
	play := func() error { return p.do(ctx, client, http.MethodPost, "/v1/streams", nil, &struct{}{}) }
	if err := play(); !errors.Is(err, errDebridgeQuota) {
		t.Fatalf("expected quota, got %v", err)
	}
	now = now.Add(20 * 24 * time.Hour)
	if a, err := p.Account(ctx); err != nil || !a.Premium {
		t.Fatalf("account did not recover: %+v %v", a, err)
	}
	if err := play(); err != nil {
		t.Fatalf("renewed quota ignored after 20 days, stream requests %d: %v", streams, err)
	}
}
