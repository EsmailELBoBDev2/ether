package store

import (
	"context"
	"database/sql/driver"
	"io"
	"strings"
)

// SQLiteInsertBatch emulates a statement-level trigger for a bulk insert. The
// schema's row triggers remain authoritative on connections outside Ether.
type SQLiteInsertBatch struct {
	Table, Marker, Flush string
}

type sqliteInsertBatchOwnerKey struct{}

// WithSQLiteInsertBatchOwner lets a transaction batch its own projection
// for the given table instead of starting a nested statement batch.
func WithSQLiteInsertBatchOwner(ctx context.Context, table string) context.Context {
	return context.WithValue(ctx, sqliteInsertBatchOwnerKey{}, table)
}

var sqliteInsertBatches = map[string]SQLiteInsertBatch{}

func RegisterSQLiteInsertBatch(batch SQLiteInsertBatch) {
	sqliteInsertBatches[batch.Table] = batch
}

func sqliteBatchFor(query string, arguments int) (SQLiteInsertBatch, bool) {
	if len(sqliteInsertBatches) == 0 {
		return SQLiteInsertBatch{}, false
	}
	tokens := sqlTokens{rest: query}
	verb := tokens.next()
	if strings.EqualFold(verb, "WITH") {
		verb, _ = tokens.withClause()
	}
	if !strings.EqualFold(verb, "INSERT") {
		return SQLiteInsertBatch{}, false
	}
	token := tokens.next()
	if strings.EqualFold(token, "OR") {
		if !strings.EqualFold(tokens.next(), "IGNORE") {
			return SQLiteInsertBatch{}, false
		}
		token = tokens.next()
	}
	if !strings.EqualFold(token, "INTO") {
		return SQLiteInsertBatch{}, false
	}
	table := strings.ToLower(strings.Trim(tokens.next(), "\"\x60[]"))
	if table == "main" && tokens.next() == "." {
		table = strings.ToLower(strings.Trim(tokens.next(), "\"\x60[]"))
	}
	batch, ok := sqliteInsertBatches[table]
	if !ok {
		return SQLiteInsertBatch{}, false
	}
	source := tokens.next()
	if source == "(" {
		tokens.skipGroup()
		source = tokens.next()
	}
	if !strings.EqualFold(source, "SELECT") && !strings.EqualFold(source, "VALUES") {
		return SQLiteInsertBatch{}, false
	}
	if strings.EqualFold(source, "VALUES") && arguments < 64 {
		values := tokens
		for i := 0; i < 16; i++ {
			if values.next() != "(" {
				return SQLiteInsertBatch{}, false
			}
			values.skipGroup()
			if i < 15 && values.next() != "," {
				return SQLiteInsertBatch{}, false
			}
		}
	}
	for token := tokens.next(); token != ""; token = tokens.next() {
		switch strings.ToUpper(token) {
		case "RETURNING", "UPDATE":
			return SQLiteInsertBatch{}, false
		case ";":
			return batch, tokens.next() == ""
		}
	}
	return batch, true
}

func (s stmtHold) execInsertBatch(ctx context.Context, args []driver.NamedValue, batch SQLiteInsertBatch) (_ driver.Result, err error) {
	conn, ok := s.owner.inner.(interface {
		driver.ExecerContext
		driver.QueryerContext
	})
	if !ok {
		return s.exec(ctx, args)
	}
	// Catalogue migrations can write the source table before the optional
	// projection has been installed.
	rows, err := conn.QueryContext(ctx, "SELECT 1 FROM sqlite_schema WHERE type='table' AND name=?", []driver.NamedValue{{Ordinal: 1, Value: batch.Marker}})
	if err != nil {
		return nil, err
	}
	var found [1]driver.Value
	nextErr := rows.Next(found[:])
	closeErr := rows.Close()
	if closeErr != nil {
		return nil, closeErr
	}
	if nextErr != nil {
		if nextErr == io.EOF {
			return s.exec(ctx, args)
		}
		return nil, nextErr
	}
	const savepoint = "ether_keyword_insert_batch"
	if _, err := conn.ExecContext(ctx, "SAVEPOINT "+savepoint, nil); err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			cleanup := context.WithoutCancel(ctx)
			_, _ = conn.ExecContext(cleanup, "ROLLBACK TO "+savepoint, nil)
			_, _ = conn.ExecContext(cleanup, "RELEASE "+savepoint, nil)
		}
	}()
	if _, err := conn.ExecContext(ctx, "INSERT INTO "+batch.Marker+" VALUES(1)", nil); err != nil {
		return nil, err
	}
	result, err := s.exec(ctx, args)
	if err != nil {
		return nil, err
	}
	if _, err := conn.ExecContext(ctx, batch.Flush, nil); err != nil {
		return nil, err
	}
	_, err = conn.ExecContext(ctx, "RELEASE "+savepoint, nil)
	return result, err
}
