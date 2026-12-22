package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"modernc.org/libc"
	sqlite3 "modernc.org/sqlite/lib"
)

const sqliteImportProgressInterval = 100

var errSQLiteImportBudget = errors.New("store: SQLite data import exceeded its execution budget")

// WithSQLiteDataImport initializes a private in-memory database from a trusted
// schema, applies data operations, then reads the result on the same connection.
// The read callback must finish its queries before returning.
func WithSQLiteDataImport(ctx context.Context, schema string, operations []string, read func(*sql.Conn) error) error {
	const vmBudget = 50_000_000
	return withSQLiteDataImport(ctx, schema, operations, vmBudget/sqliteImportProgressInterval, read)
}

func withSQLiteDataImport(ctx context.Context, schema string, operations []string, steps int32, read func(*sql.Conn) error) error {
	tls := libc.NewTLS()
	defer tls.Close()
	state := tls.Alloc(32)
	defer tls.Free(32)
	libc.AtomicStorePInt32(state, steps)
	cancelled := state + 4
	libc.AtomicStorePInt32(cancelled, 0)
	watched := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		libc.AtomicStorePInt32(cancelled, 1)
		close(watched)
	})
	defer func() {
		if !stop() {
			<-watched
		}
	}()
	args := state + 8

	// The connection closes before its progress-handler state is released.
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		return err
	}
	defer db.Close()
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()

	if _, err := conn.ExecContext(ctx, `
		PRAGMA trusted_schema = OFF;
		PRAGMA foreign_keys = ON;
		PRAGMA temp_store = MEMORY;
		PRAGMA journal_mode = MEMORY;
		PRAGMA page_size = 4096;
		PRAGMA max_page_count = 16384;
	`); err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, schema); err != nil {
		return err
	}

	if err := conn.Raw(func(driverConn any) error {
		handle, err := rawSQLiteHandle(driverConn)
		if err != nil {
			return err
		}
		// Forbid new attachments, even if SQLite adds another operation that
		// uses an attachment internally.
		for _, option := range []struct{ name, value int32 }{
			{sqlite3.SQLITE_DBCONFIG_DEFENSIVE, 1},
			{sqlite3.SQLITE_DBCONFIG_ENABLE_LOAD_EXTENSION, 0},
			{sqlite3.SQLITE_DBCONFIG_ENABLE_ATTACH_CREATE, 0},
			{sqlite3.SQLITE_DBCONFIG_ENABLE_ATTACH_WRITE, 0},
		} {
			values := libc.VaList(args, option.value, uintptr(0))
			if rc := sqlite3.Xsqlite3_db_config(tls, handle, option.name, values); rc != sqlite3.SQLITE_OK {
				return fmt.Errorf("store: configure SQLite import option %d: result %d", option.name, rc)
			}
		}
		for _, limit := range []struct{ name, value int32 }{
			{sqlite3.SQLITE_LIMIT_ATTACHED, 0},
			{sqlite3.SQLITE_LIMIT_COLUMN, 128},
			{sqlite3.SQLITE_LIMIT_LENGTH, 1 << 20},
			{sqlite3.SQLITE_LIMIT_EXPR_DEPTH, 100},
			{sqlite3.SQLITE_LIMIT_VDBE_OP, 100_000},
			{sqlite3.SQLITE_LIMIT_VARIABLE_NUMBER, 128},
		} {
			sqlite3.Xsqlite3_limit(tls, handle, limit.name, limit.value)
		}
		if rc := sqlite3.Xsqlite3_set_authorizer(tls, handle, sqliteCallback(sqliteImportAuthorize), 0); rc != sqlite3.SQLITE_OK {
			return fmt.Errorf("store: authorize SQLite data import: result %d", rc)
		}
		// The driver owns SQLite's single progress slot while executing
		// context-aware statements. Execute the operation scripts here so
		// our budget remains installed throughout each script.
		sqlite3.Xsqlite3_progress_handler(tls, handle, sqliteImportProgressInterval, sqliteCallback(sqliteImportProgress), state)
		defer sqlite3.Xsqlite3_progress_handler(tls, handle, 0, 0, 0)
		for i, query := range operations {
			if err := ctx.Err(); err != nil {
				return err
			}
			if strings.IndexByte(query, 0) >= 0 {
				return fmt.Errorf("store: SQLite data operation %d contains a zero byte", i+1)
			}
			sqlText, err := libc.CString(query)
			if err != nil {
				return err
			}
			rc := sqlite3.Xsqlite3_exec(tls, handle, sqlText, 0, 0, 0)
			libc.Xfree(tls, sqlText)
			if rc != sqlite3.SQLITE_OK {
				if libc.AtomicLoadPInt32(state) == 0 {
					return errSQLiteImportBudget
				}
				if err := ctx.Err(); err != nil {
					return err
				}
				// SQLite diagnostic text can quote the operation.
				return fmt.Errorf("store: SQLite data operation %d failed (result %d)", i+1, rc)
			}
		}
		return nil
	}); err != nil {
		return err
	}
	return errors.Join(read(conn), ctx.Err())
}

func sqliteImportProgress(_ *libc.TLS, state uintptr) int32 {
	if libc.AtomicLoadPInt32(state+4) != 0 {
		return 1
	}
	left := libc.AtomicLoadPInt32(state)
	if left <= 1 {
		libc.AtomicStorePInt32(state, 0)
		return 1
	}
	libc.AtomicStorePInt32(state, left-1)
	return 0
}

func sqliteImportAuthorize(_ *libc.TLS, _ uintptr, action int32, arg1, arg2, database, _ uintptr) int32 {
	return sqliteImportPolicy(action, libc.GoString(arg1), libc.GoString(arg2), libc.GoString(database))
}

func sqliteImportPolicy(action int32, object, argument, database string) int32 {
	switch action {
	case sqlite3.SQLITE_SELECT, sqlite3.SQLITE_TRANSACTION, sqlite3.SQLITE_SAVEPOINT, sqlite3.SQLITE_RECURSIVE:
		return sqlite3.SQLITE_OK
	case sqlite3.SQLITE_READ, sqlite3.SQLITE_INSERT, sqlite3.SQLITE_UPDATE, sqlite3.SQLITE_DELETE:
		if database == "main" && !strings.HasPrefix(strings.ToLower(object), "sqlite_") {
			return sqlite3.SQLITE_OK
		}
	case sqlite3.SQLITE_FUNCTION:
		switch strings.ToLower(argument) {
		case "abs", "coalesce", "count", "current_timestamp", "glob", "ifnull", "length", "like", "lower", "ltrim",
			"max", "min", "nullif", "replace", "round", "rtrim", "substr", "sum", "trim", "upper":
			return sqlite3.SQLITE_OK
		}
	}
	return sqlite3.SQLITE_DENY
}
