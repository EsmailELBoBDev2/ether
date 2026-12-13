package mediabrowser

import (
	"database/sql"
	"errors"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/store"
)

// A failed backend lookup does not establish that a saved login was rejected.
func temporaryIdentityFailure(err error) bool {
	if err == nil || errors.Is(err, frontend.ErrUnauthorized) || errors.Is(err, frontend.ErrNotFound) ||
		errors.Is(err, sql.ErrNoRows) || errors.Is(err, frontend.ErrRateLimited) {
		return false
	}
	if errors.Is(err, frontend.ErrIdentityUnavailable) || errors.Is(err, sql.ErrConnDone) || store.IsUnavailable(err) {
		return true
	}
	var sqliteErr *sqlite.Error
	if errors.As(err, &sqliteErr) {
		code := sqliteErr.Code() & 0xff
		return code == sqlite3.SQLITE_BUSY || code == sqlite3.SQLITE_LOCKED
	}
	// database/sql does not export its closed-DB error.
	for current := err; current != nil; current = errors.Unwrap(current) {
		if current.Error() == "sql: database is closed" {
			return true
		}
	}
	return false
}
