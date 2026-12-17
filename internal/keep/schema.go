// Package keep holds what the household asked Ether to keep ready: a title
// (later a whole show) in one version slot, the release chosen for it, the
// provider accounts that hold that release, and the jobs that get it there.
//
// This package is the data and the rules only. Nothing here talks to a
// provider or an indexer: the jobs that add releases, the observer that
// reads account lists and the Play path that reads the in-memory mirror
// arrive in later changes.
package keep

import "github.com/braedonsaunders/ether/internal/store"

// Settings belong to the keep. Each monitored title has a permanent
// binding row, even while it has no hold. Jobs reference that row and
// capture both revisions. Holds can also exist before a keep is accepted.
func init() {
	store.Register("keep", 1, `
CREATE TABLE keep_titles(
 id INTEGER PRIMARY KEY AUTOINCREMENT,
 title_key INTEGER NOT NULL,
 scope TEXT NOT NULL DEFAULT 'title' CHECK(scope IN ('title','show')),
 slot TEXT NOT NULL DEFAULT 'auto',
 profile TEXT NOT NULL DEFAULT '',
 monitor TEXT NOT NULL DEFAULT '{}',
 target_providers TEXT NOT NULL DEFAULT '[]',
 revision INTEGER NOT NULL DEFAULT 1,
 created_at INTEGER NOT NULL,
 updated_at INTEGER NOT NULL,
 UNIQUE(title_key, scope, slot)
);
CREATE TABLE keep_reasons(
 keep_id INTEGER NOT NULL REFERENCES keep_titles(id) ON DELETE CASCADE,
 reason TEXT NOT NULL,
 source TEXT NOT NULL DEFAULT '',
 created_at INTEGER NOT NULL,
 PRIMARY KEY(keep_id, reason, source)
);
CREATE TABLE keep_holds(
 id INTEGER PRIMARY KEY AUTOINCREMENT,
 release_id TEXT NOT NULL DEFAULT '',
 size INTEGER NOT NULL DEFAULT 0,
 selections TEXT NOT NULL DEFAULT '[]',
 protocol TEXT NOT NULL,
 content_key TEXT NOT NULL,
 vault_key TEXT NOT NULL DEFAULT '',
 name TEXT NOT NULL DEFAULT '',
 created_at INTEGER NOT NULL,
 verified_at INTEGER NOT NULL DEFAULT 0,
 UNIQUE(protocol,content_key)
);
CREATE TABLE keep_bindings(
 keep_id INTEGER NOT NULL REFERENCES keep_titles(id) ON DELETE CASCADE,
 title_key INTEGER NOT NULL,
 hold_id INTEGER REFERENCES keep_holds(id),
 revision INTEGER NOT NULL DEFAULT 1,
 history_revision INTEGER NOT NULL DEFAULT 1,
 recent_losses TEXT NOT NULL DEFAULT '[]',
 put_backs INTEGER NOT NULL DEFAULT 0,
 file_path TEXT NOT NULL DEFAULT '',
 file_size INTEGER NOT NULL DEFAULT 0,
 bound_by TEXT NOT NULL DEFAULT '',
 bound_at INTEGER NOT NULL DEFAULT 0,
 PRIMARY KEY(keep_id, title_key)
);
CREATE INDEX keep_bindings_title ON keep_bindings(title_key);
CREATE INDEX keep_bindings_hold ON keep_bindings(hold_id);
CREATE TABLE keep_routes(
 hold_id INTEGER NOT NULL REFERENCES keep_holds(id),
 provider_id TEXT NOT NULL,
 account_fp TEXT NOT NULL,
 selection TEXT NOT NULL DEFAULT '{}',
 item_id TEXT NOT NULL DEFAULT '',
 origin TEXT NOT NULL,
 status TEXT NOT NULL,
 seen_generation INTEGER NOT NULL DEFAULT 0,
 misses INTEGER NOT NULL DEFAULT 0,
 seen_at INTEGER NOT NULL DEFAULT 0,
 updated_at INTEGER NOT NULL,
 PRIMARY KEY(hold_id, provider_id, account_fp, item_id)
);
CREATE INDEX keep_routes_item ON keep_routes(provider_id, account_fp, item_id);
CREATE TABLE keep_account_reads(
 provider_id TEXT NOT NULL,
 account_fp TEXT NOT NULL,
 generation INTEGER NOT NULL DEFAULT 0,
 complete_at INTEGER NOT NULL DEFAULT 0,
 previous_complete_at INTEGER NOT NULL DEFAULT 0,
 attempted_at INTEGER NOT NULL DEFAULT 0,
 items INTEGER NOT NULL DEFAULT 0,
 updated_at INTEGER NOT NULL,
 PRIMARY KEY(provider_id,account_fp)
);
CREATE TABLE keep_jobs(
 id INTEGER PRIMARY KEY AUTOINCREMENT,
 keep_id INTEGER NOT NULL,
 title_key INTEGER NOT NULL,
 keep_revision INTEGER NOT NULL,
 binding_revision INTEGER NOT NULL,
 batch TEXT NOT NULL DEFAULT '',
 kind TEXT NOT NULL,
 status TEXT NOT NULL,
 outcome TEXT NOT NULL DEFAULT '',
 reason TEXT NOT NULL DEFAULT '',
 adds INTEGER NOT NULL DEFAULT 0,
 tried INTEGER NOT NULL DEFAULT 0,
 attempts TEXT NOT NULL DEFAULT '[]',
 retry_at INTEGER NOT NULL DEFAULT 0,
 owner_node TEXT NOT NULL DEFAULT '',
 lease_until INTEGER NOT NULL DEFAULT 0,
 resume_release TEXT NOT NULL DEFAULT '',
 wait_until INTEGER NOT NULL DEFAULT 0,
 waiting_since INTEGER NOT NULL DEFAULT 0,
 revision INTEGER NOT NULL DEFAULT 1,
 created_at INTEGER NOT NULL,
 updated_at INTEGER NOT NULL,
 FOREIGN KEY(keep_id,title_key) REFERENCES keep_bindings(keep_id,title_key) ON DELETE CASCADE ON UPDATE CASCADE
);
CREATE UNIQUE INDEX keep_jobs_active ON keep_jobs(keep_id,title_key) WHERE status IN ('queued','running','waiting');
CREATE INDEX keep_jobs_due ON keep_jobs(status,retry_at,wait_until,id) WHERE status IN ('queued','waiting');
CREATE INDEX keep_jobs_keep ON keep_jobs(keep_id);
CREATE INDEX keep_jobs_batch ON keep_jobs(batch) WHERE batch<>'';
`)
	// Which of Keep's own source refusals a job's last verdict was reached
	// under: known kinds only, sorted, comma-joined; no hosts or names.
	store.Register("keep", 2, `
ALTER TABLE keep_jobs ADD COLUMN coverage TEXT NOT NULL DEFAULT '';
`)
}
