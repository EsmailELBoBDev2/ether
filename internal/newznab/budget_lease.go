package newznab

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"time"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/store"
)

// The timeout bounds the send, and the margin allows the response to be
// recorded even when a node is briefly busy finishing the database write.
const budgetLeaseGrace = 15 * time.Second
const defaultBudgetLeaseTimeout = config.MaxIndexerTimeoutSeconds * time.Second

func reapBudgetLeases(ctx context.Context, db *sql.DB, now time.Time) error {
	_, err := db.ExecContext(ctx, `DELETE FROM newznab_budget_leases WHERE expires_at<=?`, now.UnixNano())
	return err
}

func (c *Client) reserveDBBudget(ctx context.Context, ep quotaEndpoint, day, kind string, feed bool, timeout time.Duration, check func(budgetSnapshot) error) (func(bool) (bool, error), error) {
	tx, err := c.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	// Lock this account/day before reading or adding leases. A waiter on
	// another node reads the newly committed leases after taking the lock.
	if _, err := tx.ExecContext(ctx, `INSERT INTO newznab_budget(indexer_id, day) VALUES (?, ?)
		ON CONFLICT(indexer_id, day) DO UPDATE SET day=excluded.day`, ep.id, day); err != nil {
		return nil, err
	}
	now := c.now()
	if _, err := tx.ExecContext(ctx, `DELETE FROM newznab_budget_leases WHERE indexer_id=? AND day=? AND expires_at<=?`,
		ep.id, day, now.UnixNano()); err != nil {
		return nil, err
	}
	// Keep the admission date fixed even if we took the lock at midnight.
	snap, err := readBudgetSnapshotForDay(ctx, tx, ep, day, now)
	if err != nil {
		return nil, err
	}
	if err := check(snap); err != nil {
		// Keep the cleanup even if the completed usage exhausts the budget.
		if commitErr := tx.Commit(); commitErr != nil {
			return nil, commitErr
		}
		return nil, err
	}
	if timeout <= 0 {
		if err := chargeBudget(ctx, tx, ep.id, day, kind, feed); err != nil {
			return nil, err
		}
		return func(sent bool) (bool, error) { return sent, nil }, tx.Commit()
	}
	lease := rand.Text()
	expires := now.Add(max(timeout, defaultBudgetLeaseTimeout) + budgetLeaseGrace)
	if _, err := tx.ExecContext(ctx, `INSERT INTO newznab_budget_leases(id, indexer_id, day, kind, feed, expires_at)
		VALUES (?, ?, ?, ?, ?, ?)`, lease, ep.id, day, kind, store.BoolInt(feed), expires.UnixNano()); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return func(sent bool) (bool, error) {
		wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		if !sent {
			_, err := c.db.ExecContext(wctx, `DELETE FROM newznab_budget_leases WHERE id=?`, lease)
			return false, err
		}
		return c.commitBudgetLease(wctx, lease, ep.id, day, kind, feed)
	}, nil
}

func (c *Client) commitBudgetLease(ctx context.Context, lease, id, day, kind string, feed bool) (bool, error) {
	tx, err := c.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	// Take locks in the same order as reserveDBBudget.
	if _, err := tx.ExecContext(ctx, `UPDATE newznab_budget SET day=day WHERE indexer_id=? AND day=?`, id, day); err != nil {
		return false, err
	}
	var removed string
	err = tx.QueryRowContext(ctx, `DELETE FROM newznab_budget_leases WHERE id=? RETURNING id`, lease).Scan(&removed)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if err := chargeBudget(ctx, tx, id, day, kind, feed); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

func chargeBudget(ctx context.Context, tx *sql.Tx, id, day, kind string, feed bool) error {
	column := "hits"
	if kind == "grab" {
		column = "grabs"
	}
	q := `UPDATE newznab_budget SET ` + column + `=` + column + `+1`
	if feed {
		q += `, feed_hits=feed_hits+1`
	}
	_, err := tx.ExecContext(ctx, q+` WHERE indexer_id=? AND day=?`, id, day)
	return err
}
