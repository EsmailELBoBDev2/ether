package viewerpolicy

import (
	"context"
	"database/sql"

	"github.com/braedonsaunders/ether/internal/store"
)

func init() {
	store.Register("viewer_policy", 12, "SELECT 1;")
	store.RegisterSQLiteApply("viewer_policy", 12, func(ctx context.Context, tx *sql.Tx) error {
		// This counter also coordinates sign-in with a Plex friend sync.
		// The auth_users and identity triggers track actual access changes.
		if _, err := tx.ExecContext(ctx, sqliteDropAll("auth_membership_epoch")); err != nil {
			return err
		}
		var present int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='auth_users'`).Scan(&present); err != nil || present == 0 {
			return err
		}
		_, err := tx.ExecContext(ctx, `DROP TRIGGER IF EXISTS viewer_policy_auth_users_update; `+
			effectiveUpdate("auth_users", authPolicyColumns+", stream_limit", store.SQLite))
		return err
	})

	// Statement transition tables contain matched rows, including no-op
	// updates such as the write used to serialize membership changes.
	// EXCEPT ALL compares only rows in the statement and preserves multiplicity.
	//
	// A transaction queues one publication. Its deferred trigger advances the
	// durable epoch just before commit, so bulk imports don't hold the epoch
	// row while doing catalogue work. Rollback (including to a savepoint)
	// removes both the queue entry and any advance. No queue rows persist.
	store.RegisterDialect("viewer_policy", 12, store.Postgres, `
CREATE TABLE IF NOT EXISTS viewer_policy_pending (transaction_id BIGINT PRIMARY KEY);
CREATE OR REPLACE FUNCTION viewer_policy_publish_pending() RETURNS trigger LANGUAGE plpgsql AS $f$
BEGIN
 UPDATE viewer_policy_epoch SET generation=generation+1 WHERE id=1;
 DELETE FROM viewer_policy_pending WHERE transaction_id=NEW.transaction_id;
 RETURN NULL;
END $f$;
DROP TRIGGER IF EXISTS viewer_policy_publish_pending ON viewer_policy_pending;
CREATE CONSTRAINT TRIGGER viewer_policy_publish_pending AFTER INSERT ON viewer_policy_pending
DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION viewer_policy_publish_pending();

CREATE OR REPLACE FUNCTION viewer_policy_advance() RETURNS void LANGUAGE plpgsql AS $f$
BEGIN
 IF current_setting('ether.viewer_policy_advanced', true) IS DISTINCT FROM 'on' THEN
  INSERT INTO viewer_policy_pending(transaction_id) VALUES(txid_current());
  PERFORM set_config('ether.viewer_policy_advanced', 'on', true);
 END IF;
END $f$;

CREATE OR REPLACE FUNCTION viewer_policy_bump_updated() RETURNS trigger LANGUAGE plpgsql AS $f$
BEGIN
 IF current_setting('ether.viewer_policy_advanced', true) IS DISTINCT FROM 'on'
    AND EXISTS (SELECT to_jsonb(n) FROM n EXCEPT ALL SELECT to_jsonb(o) FROM o) THEN
  PERFORM viewer_policy_advance();
 END IF;
 RETURN NULL;
END $f$;
`+pgGuard("auth_membership_epoch", `
DROP TRIGGER IF EXISTS viewer_policy_auth_membership_epoch ON auth_membership_epoch;
DROP TRIGGER IF EXISTS viewer_policy_auth_membership_epoch_insert ON auth_membership_epoch;
DROP TRIGGER IF EXISTS viewer_policy_auth_membership_epoch_update ON auth_membership_epoch;
DROP TRIGGER IF EXISTS viewer_policy_auth_membership_epoch_delete ON auth_membership_epoch;
`)+pgGuard("auth_users", `DROP TRIGGER IF EXISTS viewer_policy_auth_users_update ON auth_users; `+
		effectiveUpdate("auth_users", authPolicyColumns+", stream_limit", store.Postgres)))
}
