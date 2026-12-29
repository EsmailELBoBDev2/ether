package store

import (
	"context"
	"database/sql/driver"
	"errors"
	"log/slog"
	"strings"
	"sync/atomic"

	"github.com/braedonsaunders/ether/internal/core"
)

// pgReadMode is shared by the request and worker pools of one store.
type pgReadMode struct {
	serial atomic.Bool
	log    *slog.Logger
}

func (m *pgReadMode) disableParallelReads(ctx context.Context, err error) bool {
	if m == nil || !postgresIndexSharedMemory(err) {
		return false
	}
	if !m.serial.Swap(true) {
		log := m.log
		if log == nil {
			log = slog.Default()
		}
		log.WarnContext(ctx, "PostgreSQL ran out of shared memory; using serial queries until restart")
	}
	return true
}

func (c *pgConn) applyReadMode(ctx context.Context) error {
	if c.serial || c.readMode == nil || !c.readMode.serial.Load() {
		return nil
	}
	conn := c.inner.Conn()
	if conn.PgConn().TxStatus() != 'I' {
		return nil
	}
	// A prepared statement can have a cached parallel plan. Discard plans
	// without releasing prepared statements or other session resources.
	if _, err := conn.Exec(ctx, `SET max_parallel_workers_per_gather = 0; DISCARD PLANS`); err != nil {
		return err
	}
	c.serial = true
	return nil
}

type retryablePostgresReadKey struct{}

// withRetryablePostgresRead marks a read with no durable or session effects.
// Queries with row-returning writes must never use this path.
func withRetryablePostgresRead(ctx context.Context) context.Context {
	return context.WithValue(ctx, retryablePostgresReadKey{}, true)
}

func retryablePostgresRead(ctx context.Context, query string) bool {
	if ctx.Err() != nil {
		return false
	}
	read, _ := ctx.Value(retryablePostgresReadKey{}).(bool)
	if !read && !core.PublishedCollectionReads(ctx) {
		return false
	}
	query = strings.TrimSuffix(strings.TrimSpace(query), ";")
	if strings.ContainsRune(query, ';') || classifySQL(query, true) != readsRows {
		return false
	}
	// SELECT INTO creates a table. classifySQL only uses the opening verb.
	tokens := sqlTokens{rest: query, postgres: true}
	for token := tokens.next(); token != ""; token = tokens.next() {
		if strings.EqualFold(token, "INTO") {
			return false
		}
	}
	return true
}

func (c *pgConn) query(ctx context.Context, query string, args []driver.NamedValue, run func() (driver.Rows, error)) (driver.Rows, error) {
	if err := c.applyReadMode(ctx); err != nil {
		return nil, err
	}
	idle := c.inner.Conn().PgConn().TxStatus() == 'I'
	rows, err := measurePGQuery(ctx, c.domain, query, args, run)
	// pgx preloads the first row before handing a Rows to database/sql.
	// Once it hands over Rows the consumer owns the stream, including errors.
	if !c.readMode.disableParallelReads(ctx, err) || c.serial || !idle || !retryablePostgresRead(ctx, query) {
		return rows, err
	}
	if serialErr := c.applyReadMode(ctx); serialErr != nil {
		return nil, errors.Join(err, serialErr)
	}
	return measurePGQuery(ctx, c.domain, query, args, run)
}

func (c *pgConn) exec(ctx context.Context, query string, args []driver.NamedValue, run func() (driver.Result, error)) (driver.Result, error) {
	if err := c.applyReadMode(ctx); err != nil {
		return nil, err
	}
	return measurePGExec(ctx, c.domain, query, args, run)
}
