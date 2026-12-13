package simkl

import "github.com/braedonsaunders/ether/internal/store"

func init() {
	store.RegisterAfter("simkl_delivery", "simkl")
	store.Register("simkl_delivery", 1, `
ALTER TABLE simkl_outbox ADD COLUMN retry_at BIGINT NOT NULL DEFAULT 0;
CREATE INDEX simkl_outbox_delivery ON simkl_outbox(user_id,watched_at,rating_key);
`)
}
