package match

import (
	"strings"
	"testing"

	"github.com/braedonsaunders/ether/internal/store"
	"github.com/braedonsaunders/ether/internal/vault"
)

func TestVaultRetentionSchema(t *testing.T) {
	for _, tc := range []struct{ name, alter string }{
		{"installed", ""},
		{"without holds", "ALTER TABLE keep_holds RENAME TO old_holds"},
		{"without bindings", "ALTER TABLE keep_bindings RENAME TO old_bindings"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			db := store.OpenTest(t)
			if tc.alter != "" {
				_, err := db.ExecContext(ctx, tc.alter)
				check(t, err)
			}
			v := must(vault.Open(ctx, vault.Options{Dir: t.TempDir(), DB: db}))
			for _, c := range []string{"a", "b"} {
				_, err := v.Put(ctx, vault.PutRequest{Torrent: &vault.Torrent{InfoHash: strings.Repeat(c, 40)}})
				check(t, err)
				v.(vault.Capper).SetCapBytes(1)
			}
		})
	}
}
