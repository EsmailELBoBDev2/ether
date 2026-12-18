package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

const (
	AvailabilityPolicyVersion = 2
	AvailabilityPolicyPrefix  = "gate-v4:"
)

var AvailabilityFeedUpgradeLock = LockHash("availability:feed-generation-upgrade")
var ErrAvailabilityPolicyChanged = errors.New("availability policy changed during the upgrade")

// GuardAvailabilityPolicyWrite checks the version used to compute the write,
// including work captured before this node noticed a peer's migration. The
// relabel takes the exclusive lock through commit.
func GuardAvailabilityPolicyWrite(ctx context.Context, db *sql.DB, tx *sql.Tx, policy string) error {
	if DialectOf(db) != Postgres {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock_shared(CAST(? AS BIGINT))`, AvailabilityFeedUpgradeLock); err != nil {
		return err
	}
	var migrated bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM availability_feed_generation_upgrades WHERE version=?)`, AvailabilityPolicyVersion).Scan(&migrated); err != nil {
		return err
	}
	if migrated != strings.HasPrefix(policy, AvailabilityPolicyPrefix) {
		return ErrAvailabilityPolicyChanged
	}
	return nil
}
