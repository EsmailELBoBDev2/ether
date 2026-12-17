package vault

import (
	"context"
	"database/sql"
	"errors"

	"github.com/braedonsaunders/ether/internal/config"
)

const pluginNZBCapBytes int64 = 2 << 30

// Older plugin frames lack an owner alias. Require the plugin source prefix
// as well as a legacy alias, since those aliases could also name collisions.
const pluginOwnedCTE = `
	plugin_owned AS (
		SELECT r.key,r.len FROM vault_releases r
		WHERE r.dead=0 AND (r.plugin_nzb_owner<>'' OR (r.source LIKE '` + config.PluginIndexerPrefix + `%' AND EXISTS (
			SELECT 1 FROM vault_aliases a WHERE a.key=r.key
			AND a.indexer_id='plugin:nzb' AND a.release_id NOT LIKE 'v2:%' AND a.nzb_evicted=0
		)))
	)`

const pluginQuotaCTEs = pluginOwnedCTE + `,
	plugin_passwords AS (
		SELECT a.key,a.release_id,a.nzb_release_id,LENGTH(a.nzb_password) AS bytes
		FROM vault_aliases a
		WHERE a.indexer_id='plugin:nzb' AND a.nzb_evicted=0 AND a.nzb_password<>''
	),
	quota_entries AS (
		SELECT p.key,p.len + COALESCE(SUM(a.bytes),0) AS bytes
		FROM plugin_owned p LEFT JOIN plugin_passwords a ON a.key=p.key
		GROUP BY p.key,p.len
	)`

func pluginQuotaBytes(ctx context.Context, tx *sql.Tx) (int64, error) {
	var total int64
	err := tx.QueryRowContext(ctx, `WITH `+pluginQuotaCTEs+`
		SELECT COALESCE((SELECT SUM(len) FROM plugin_owned),0)
		     + COALESCE((SELECT SUM(bytes) FROM plugin_passwords),0)`).Scan(&total)
	return total, err
}

func (v *library) evictPluginQuota(ctx context.Context, tx *sql.Tx, alias string, keep ...Key) error {
	total, err := pluginQuotaBytes(ctx, tx)
	if err != nil || total <= pluginNZBCapBytes {
		return err
	}
	// Reclaim collision passwords without changing their shared frames.
	// A pin or hold on one release protects its alias, even when several
	// plugins point to the same indexer-owned key.
	pinned, err := v.retainedIDs(ctx, tx, append(keep, Key(alias))...)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `WITH `+pluginQuotaCTEs+`,
		pin_ids(id) AS (`+v.retainedIDRows()+`),
		candidates AS (
			SELECT a.release_id,
			       SUM(a.bytes) OVER (ORDER BY CASE WHEN r.dead=0 THEN 1 ELSE 0 END,r.last_used,a.release_id) - a.bytes AS prior
			FROM plugin_passwords a JOIN vault_releases r ON r.key=a.key
			WHERE NOT EXISTS (SELECT 1 FROM plugin_owned p WHERE p.key=a.key)
			  AND NOT EXISTS (SELECT 1 FROM pin_ids p WHERE p.id IN (a.release_id,NULLIF(a.nzb_release_id,'')))
		)
		UPDATE vault_aliases SET nzb_password='',nzb_evicted=1
		WHERE indexer_id=? AND release_id IN (SELECT release_id FROM candidates WHERE prior<?)`,
		string(pinned), PluginNZBAliasIndexer, total-pluginNZBCapBytes)
	if err != nil {
		return err
	}
	total, err = pluginQuotaBytes(ctx, tx)
	if err != nil || total <= pluginNZBCapBytes {
		return err
	}
	if err := v.evictQuotaRecords(ctx, tx, pluginQuotaCTEs, string(pinned), total-pluginNZBCapBytes); err != nil {
		return err
	}
	if alias == "" {
		return nil // compaction can leave protected entries above the cap
	}
	total, err = pluginQuotaBytes(ctx, tx)
	if err == nil && total > pluginNZBCapBytes {
		return errors.New("vault: plugin NZB storage is full")
	}
	return err
}
