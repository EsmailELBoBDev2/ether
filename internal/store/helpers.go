package store

import (
	"iter"
	"slices"
	"strconv"
	"strings"
)

// Placeholders builds an IN-list. Empty lists use NULL; callers should guard them.
func Placeholders(n int) string {
	if n <= 0 {
		return "NULL"
	}
	return strings.Repeat("?,", n-1) + "?"
}

// Chunks iterates bounded batches without copying the source slice.
func Chunks[T any](items []T, size int) iter.Seq[[]T] { return slices.Chunk(items, size) }

// ForUpdate is the row locking suffix for the selected database.
func ForUpdate(d Dialect) string {
	if d == Postgres {
		return " FOR UPDATE"
	}
	return ""
}

// BoolInt is the portable SQL boolean representation.
func BoolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// IntegerKeyRows binds any number of integer keys as one parameter. Use the
// returned SELECT inside IN or as the input to a keyed join.
//
// PostgreSQL unnests a bigint array. Its planner sizes unnest from the
// array (exactly for a custom plan, 10 rows for a generic one), where
// json_array_elements_text is always taken as 100 rows. That guess made
// PostgreSQL hash-join a sequential scan of the keyed table up to about ten
// times the size at which it would otherwise probe the key index.
func IntegerKeyRows[T ~int64](dialect Dialect, keys []T) (query, arg string) {
	start, end := byte('['), byte(']')
	if dialect == Postgres {
		start, end = '{', '}'
	}
	data := make([]byte, 0, len(keys)*12+2)
	data = append(data, start)
	for i, key := range keys {
		if i > 0 {
			data = append(data, ',')
		}
		data = strconv.AppendInt(data, int64(key), 10)
	}
	data = append(data, end)
	if dialect == Postgres {
		return "SELECT unnest(CAST(CAST(? AS TEXT) AS BIGINT[]))", string(data)
	}
	return "SELECT value FROM json_each(?)", string(data)
}

// IntegerKeyLookup reads columns of table for any number of integer keys of
// its indexed column, bound as one parameter. PostgreSQL drives one index
// probe per distinct key, so the read never turns into a scan of the table
// however its size compares with the request's keys. columns must not be
// qualified.
func IntegerKeyLookup[T ~int64](dialect Dialect, keys []T, table, column, columns string) (query, arg string) {
	source, arg := IntegerKeyRows(dialect, keys)
	if dialect == Postgres {
		return "SELECT hit.* FROM (SELECT DISTINCT k AS key FROM (" + source + ") AS wanted(k)) AS keys CROSS JOIN LATERAL (SELECT " +
			columns + " FROM " + table + " WHERE " + column + "=keys.key OFFSET 0) AS hit", arg
	}
	return "SELECT " + columns + " FROM " + table + " WHERE " + column + " IN (" + source + ")", arg
}
