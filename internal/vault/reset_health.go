package vault

import (
	"context"
	"slices"
)

// HealthReset forgets the health of the records a release names, for the
// owner's explicit Unblock.
type HealthReset interface {
	// ResetReleaseHealth sets every live record an alias with release id
	// releaseID names (under any indexer) to unknown health, with no health
	// time and no scope, whatever its verdict and the providers it was seen
	// on, so the next Play checks it afresh from its stored bytes. It
	// returns the records it changed. Removed, evicted and rejected records,
	// records already reset, aliases, payloads and use counts are left
	// alone. Only stored aliases match: an episode id the vault never
	// stored names nothing, even when its pack is stored.
	ResetReleaseHealth(ctx context.Context, releaseID string) ([]Key, error)
}

// resetReleaseHealthSQL is one statement, so no check can land between
// choosing the records and resetting them.
const resetReleaseHealthSQL = `UPDATE vault_releases SET health=?,health_at=0,outcome_scope=''
	WHERE dead=0 AND (health<>? OR outcome_scope<>'' OR health_at<>0)
	AND key IN (SELECT key FROM vault_aliases WHERE release_id=?)
	RETURNING key`

func (v *library) ResetReleaseHealth(ctx context.Context, releaseID string) ([]Key, error) {
	if releaseID == "" {
		return nil, nil
	}
	rows, err := v.DB.QueryContext(ctx, resetReleaseHealthSQL, HealthUnknown, HealthUnknown, releaseID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var keys []Key
	for rows.Next() {
		var k Key
		if err := rows.Scan(&k); err != nil {
			return nil, err
		}
		keys = append(keys, k)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, k := range keys {
		v.healthChanged(ctx, k, HealthUnknown)
	}
	slices.Sort(keys)
	return keys, nil
}
