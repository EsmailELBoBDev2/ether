package clusterplayback

import (
	"context"
	"database/sql"
	"errors"
	"sync"
)

type maintenanceKey struct {
	session    string
	generation int64
}

type maintenanceCursor struct {
	mu    sync.Mutex
	after maintenanceKey
}

type maintenanceEntry[T any] struct {
	key   maintenanceKey
	value T
}

func (c *maintenanceCursor) sessions(ctx context.Context, db *sql.DB, limit int, query string, visit func(string) error, filters ...any) error {
	return maintenancePage(ctx, c, limit, func(after maintenanceKey, fetch int) (*sql.Rows, error) {
		args := append([]any{after.session}, filters...)
		return db.QueryContext(ctx, query, append(args, fetch)...)
	}, func(rows *sql.Rows) (maintenanceEntry[string], error) {
		var id string
		err := rows.Scan(&id)
		return maintenanceEntry[string]{key: maintenanceKey{session: id}, value: id}, err
	}, visit)
}

// Read one page before doing reconciliation work. The extra row detects the
// end without spending a tick on an empty page when the last page is full.
func maintenancePage[T any](ctx context.Context, cursor *maintenanceCursor, limit int, query func(maintenanceKey, int) (*sql.Rows, error), scan func(*sql.Rows) (maintenanceEntry[T], error), visit func(T) error) error {
	if limit <= 0 || !cursor.mu.TryLock() {
		return nil
	}
	defer cursor.mu.Unlock()

	page, more, err := readMaintenancePage(limit, cursor.after, query, scan)
	if err != nil {
		return err
	}
	if len(page) == 0 && cursor.after.session != "" {
		// The remaining rows may have been deleted since the last scan.
		cursor.after = maintenanceKey{}
		page, more, err = readMaintenancePage(limit, cursor.after, query, scan)
		if err != nil {
			return err
		}
	}
	var result error
	for _, entry := range page {
		if err := ctx.Err(); err != nil {
			return errors.Join(result, err)
		}
		if err := visit(entry.value); err != nil {
			result = errors.Join(result, err)
		}
		cursor.after = entry.key
	}
	if !more {
		cursor.after = maintenanceKey{}
	}
	return result
}

func readMaintenancePage[T any](limit int, after maintenanceKey, query func(maintenanceKey, int) (*sql.Rows, error), scan func(*sql.Rows) (maintenanceEntry[T], error)) ([]maintenanceEntry[T], bool, error) {
	rows, err := query(after, limit+1)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	var page []maintenanceEntry[T]
	for rows.Next() {
		if len(page) == limit {
			return page, true, nil
		}
		entry, err := scan(rows)
		if err != nil {
			return nil, false, err
		}
		page = append(page, entry)
	}
	return page, false, rows.Err()
}
