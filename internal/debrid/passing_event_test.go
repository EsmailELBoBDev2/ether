package debrid

import (
	"context"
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
