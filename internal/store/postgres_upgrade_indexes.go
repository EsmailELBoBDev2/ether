package store

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"time"
)

type deferPostgresIndexesKey struct{}

type upgradeIndex struct {
	name       string
	definition string
}

var upgradeIndexDDL = regexp.MustCompile(`(?is)^CREATE INDEX (?:IF NOT EXISTS )?([a-z_][a-z_0-9]*)\s+ON\s+(.+)$`)

// These migrations contain only optional query indexes. PostgreSQL never
// pins them by name, and subsequent schema migrations work without them.
func deferredPostgresIndexes(m migration) []upgradeIndex {
	switch m.component {
	case "catalog_client_sort", "catalog_scoped_search", "catalog_latest_movie", "catalog_discovery_episode_seek", "state_completed_home_window":
		if m.version != 1 {
			return nil
		}
	case "catalog_union_added_order":
		if m.version != 1 && m.version != 2 {
			return nil
		}
	default:
		return nil
	}
	if m.pgApply != nil {
		return nil
	}
	var indexes []upgradeIndex
	for _, statement := range strings.Split(m.sqlFor(Postgres), ";") {
		statement = strings.TrimSpace(statement)
		if statement == "" {
			continue
		}
		match := upgradeIndexDDL.FindStringSubmatch(statement)
		if match == nil {
			return nil
		}
		indexes = append(indexes, upgradeIndex{name: match[1], definition: match[2]})
	}
	return indexes
}

// RunDeferredPostgresIndexes builds indexes after readiness. Temporary names
// allow a previous binary to apply the original migration after interruption.
// Only the short final rename transaction records the migration as applied.
func RunDeferredPostgresIndexes(ctx context.Context, primary *sql.DB, gate MigrationGate, log *slog.Logger) {
	db := BackgroundDB(primary)
	for _, m := range pendingFor(ctx) {
		indexes := deferredPostgresIndexes(m)
		if len(indexes) == 0 {
			continue
		}
		for ctx.Err() == nil {
			var applied bool
			err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE component=? AND version=?)`,
				m.component, m.version).Scan(&applied)
			if err == nil && applied {
				break
			}
			if err == nil {
				var finished bool
				finished, err = TryPostgresIndexBuild(ctx, db, func(conn *sql.Conn) error {
					return finishDeferredPostgresIndexes(ctx, conn, gate, m, indexes)
				})
				if finished {
					break
				}
			}
			if err != nil && ctx.Err() == nil {
				log.Warn("store: deferred PostgreSQL indexes will retry", "component", m.component, "version", m.version, "err", err)
			}
			timer := time.NewTimer(15 * time.Second)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}
	}
}

func finishDeferredPostgresIndexes(ctx context.Context, conn *sql.Conn, gate MigrationGate, m migration, indexes []upgradeIndex) error {
	var applied bool
	if err := conn.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE component=? AND version=?)`,
		m.component, m.version).Scan(&applied); err != nil || applied {
		return err
	}
	if gate != nil {
		if err := gate(ctx, conn, []string{fmt.Sprintf("%s/%d", m.component, m.version)}); err != nil {
			return err
		}
	}
	for _, index := range indexes {
		if err := BuildPostgresIndex(ctx, conn, upgradeIndexName(index.name), index.definition); err != nil {
			return err
		}
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, index := range indexes {
		if _, err := tx.ExecContext(ctx, "ALTER INDEX "+upgradeIndexName(index.name)+" RENAME TO "+index.name); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations(component,version) VALUES(?,?)`, m.component, m.version); err != nil {
		return err
	}
	return tx.Commit()
}

func upgradeIndexName(name string) string {
	return fmt.Sprintf("ether_upgrade_%016x", uint64(LockHash(name)))
}
