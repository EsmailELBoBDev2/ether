package debrid

import (
	"context"
	"github.com/braedonsaunders/ether/internal/config"
	"testing"
	"time"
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
