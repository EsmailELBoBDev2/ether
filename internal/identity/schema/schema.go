package schema

import "github.com/braedonsaunders/ether/internal/store"

func init() {
	store.RegisterAfter("identity_links", "auth")
	store.Register("identity_links", 1, `
CREATE TABLE identity_links (
 id INTEGER PRIMARY KEY AUTOINCREMENT,
 viewer_id INTEGER NOT NULL REFERENCES auth_users(id) ON DELETE CASCADE,
 provider TEXT NOT NULL,
 subject TEXT NOT NULL,
 display TEXT NOT NULL DEFAULT '',
 verified_at INTEGER NOT NULL DEFAULT 0,
 password_hash TEXT NOT NULL DEFAULT '',
 UNIQUE(provider, subject)
);
CREATE INDEX identity_links_viewer ON identity_links(viewer_id);
`)
	store.Register("identity_links", 2, `CREATE INDEX identity_links_local_viewer ON identity_links(viewer_id) WHERE provider='local';`)
	// An account from before creation times were recorded takes its
	// earliest known event once, so reading a viewer never derives it. Later
	// activity fills any account still without one (auth's last-seen write).
	store.Register("identity_links", 3, `UPDATE auth_users SET created_at=COALESCE((SELECT MIN(event_time) FROM (
 SELECT verified_at AS event_time FROM identity_links WHERE viewer_id=auth_users.id AND verified_at>0
 UNION ALL SELECT created_at AS event_time FROM auth_tokens WHERE user_id=auth_users.id AND created_at>0
 UNION ALL SELECT last_seen_at AS event_time WHERE last_seen_at>0) AS known_times),0)
WHERE created_at<=0;`)
}
