package plugins

import (
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/config"
)

func TestCredentialMigrationRetriesAfterContention(t *testing.T) {
	ctx := t.Context()
	env := newTestEnv(t)
	sealer, err := config.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	env.m.store.sealer = sealer
	rec := env.installHello(t, "1.0.0")
	db := env.m.store.db
	if _, err := db.ExecContext(ctx, `UPDATE plugins_settings SET settings='{"api_token":"fixture"}' WHERE plugin=?`, rec.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `CREATE TRIGGER fixture_cas_conflict BEFORE UPDATE ON plugins_settings
		BEGIN SELECT RAISE(IGNORE); END`); err != nil {
		t.Fatal(err)
	}
	if err := env.m.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if !env.m.settingsQuarantined(rec.ID) {
		t.Fatal("plugin with unfinished migration started")
	}
	if _, err := db.ExecContext(ctx, `DROP TRIGGER fixture_cas_conflict`); err != nil {
		t.Fatal(err)
	}
	env.m.runOnce(ctx, map[string]time.Time{})
	if env.m.settingsQuarantined(rec.ID) {
		t.Fatal("scheduler did not clear quarantine after migration")
	}
	row, err := env.m.store.settings(ctx, rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, public := row.Settings["api_token"]; public || !config.IsSealed(row.Secrets["api_token"]) {
		t.Fatal("retry did not seal the credential")
	}
}
