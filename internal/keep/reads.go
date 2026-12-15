package keep

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
)

func sighting(status RouteStatus) bool {
	return status == RoutePresent || status == RoutePending || status == RouteCached
}

// PutRoute records positive evidence, including from presence-only lists.
// Only a complete account read can advance the generation or count a miss.
func (s *Store) PutRoute(ctx context.Context, r Route) error {
	if r.AccountFP == "" || r.ProviderID == "" || !sighting(r.Status) || r.Origin != OriginAdded && r.Origin != OriginMatched && r.Origin != OriginServed {
		return fmt.Errorf("keep: invalid route")
	}
	return s.tx(ctx, func(tx *sql.Tx) error {
		h, err := scanHold(tx.QueryRowContext(ctx, `UPDATE keep_holds SET name=name WHERE id=? RETURNING `+holdColumns, r.HoldID))
		if err != nil {
			return err
		}
		if _, err = rememberSelections(ctx, tx, h, []Selection{r.Selection}); err != nil {
			return err
		}
		selection, err := json.Marshal(r.Selection)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO keep_routes(hold_id,provider_id,account_fp,item_id,selection,origin,status,seen_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?)
ON CONFLICT(hold_id,provider_id,account_fp,item_id) DO UPDATE SET
 origin=CASE WHEN keep_routes.origin='matched' THEN keep_routes.origin ELSE excluded.origin END,
 selection=CASE WHEN excluded.selection='{}' THEN keep_routes.selection ELSE excluded.selection END,
 status=excluded.status,misses=0,seen_at=excluded.seen_at,updated_at=excluded.updated_at`, r.HoldID, r.ProviderID, r.AccountFP, r.ItemID, string(selection), r.Origin, r.Status, ms(r.SeenAt), ms(s.now()))
		return err
	})
}

// CompleteRead applies a complete inventory once. Generation is the value
// before the read (zero on the first read). Itemless services never miss.
func (s *Store) CompleteRead(ctx context.Context, a AccountRead, items map[string]RouteStatus) error {
	if a.ProviderID == "" || a.AccountFP == "" || a.AttemptedAt.IsZero() || a.CompleteAt.Before(a.AttemptedAt) {
		return fmt.Errorf("keep: missing account or completion time")
	}
	now := ms(s.now())
	return s.tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO keep_account_reads(provider_id,account_fp,updated_at) VALUES(?,?,?) ON CONFLICT DO NOTHING`, a.ProviderID, a.AccountFP, now); err != nil {
			return err
		}
		if err := changed(tx.ExecContext(ctx, `UPDATE keep_account_reads SET generation=generation+1,previous_complete_at=complete_at,complete_at=?,attempted_at=?,items=?,updated_at=? WHERE provider_id=? AND account_fp=? AND generation=?`, ms(a.CompleteAt), ms(a.AttemptedAt), len(items), now, a.ProviderID, a.AccountFP, a.Generation)); err != nil {
			return err
		}
		for id, status := range items {
			if id == "" || !sighting(status) {
				return fmt.Errorf("keep: invalid sighting")
			}
		}
		// Work scales with tracked items even for a large account inventory.
		rows, err := tx.QueryContext(ctx, `SELECT DISTINCT item_id FROM keep_routes WHERE provider_id=? AND account_fp=? AND item_id<>'' ORDER BY item_id`, a.ProviderID, a.AccountFP)
		if err != nil {
			return err
		}
		defer rows.Close()
		var seen []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return err
			}
			if _, ok := items[id]; ok {
				seen = append(seen, id)
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}
		for _, id := range seen {
			if _, err := tx.ExecContext(ctx, `UPDATE keep_routes SET status=?,misses=0,seen_generation=?,seen_at=?,updated_at=? WHERE provider_id=? AND account_fp=? AND item_id=?`, items[id], a.Generation+1, ms(a.CompleteAt), now, a.ProviderID, a.AccountFP, id); err != nil {
				return err
			}
		}
		_, err = tx.ExecContext(ctx, `UPDATE keep_routes SET misses=misses+1,status=CASE WHEN misses>=1 THEN 'gone' ELSE status END,updated_at=?
WHERE provider_id=? AND account_fp=? AND item_id<>'' AND updated_at<? AND seen_generation<? AND status<>'gone'`, now, a.ProviderID, a.AccountFP, ms(a.AttemptedAt), a.Generation+1)
		return err
	})
}
