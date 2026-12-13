package plugins

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/braedonsaunders/ether/internal/store"
)

func TestHostAccessCacheAcrossManagers(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t)
	rec := env.installHello(t, "1.0.0")
	// A separate manager shares the database and receives no notifications.
	reader, err := New(Deps{DB: env.m.store.db})
	if err != nil {
		t.Fatal(err)
	}
	h := reader.HostFor(rec.ID)
	reads, stats := store.WithQueryStats(ctx)
	for range 5 {
		if _, _, err := h.KVGet(reads, "missing"); err != nil {
			t.Fatal(err)
		}
	}
	var fills int64
	for _, statement := range stats.Statements() {
		if strings.Contains(statement.SQL, "FROM plugins_installed") {
			fills += statement.Count
		}
	}
	if fills != 1 {
		t.Fatalf("five host calls ran %d snapshot queries, want 1", fills)
	}

	if _, err := h.SecretGet(ctx, "api_token"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("secret before revoke: %v, want unsaved secret", err)
	}
	if err := env.m.SetGrants(ctx, rec.ID, Grants{Revoked: []string{"secrets"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.SecretGet(ctx, "api_token"); !errors.Is(err, ErrPermissionDenied) {
		t.Fatalf("first host call after revoke: %v, want permission denied", err)
	}
	if err := env.m.SetEnabled(ctx, rec.ID, false); err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.KVGet(ctx, "missing"); !errors.Is(err, ErrDisabled) {
		t.Fatalf("first host call after disable: %v, want disabled", err)
	}
}
