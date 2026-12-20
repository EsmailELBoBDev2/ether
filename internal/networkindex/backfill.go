package networkindex

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"sync"

	"github.com/braedonsaunders/ether/internal/store"
)

// Online backfills of the network index.
//
// network_index/1 and each network_index_links_<scope>/1 install their
// tables and the triggers that keep them current, and nothing that reads the
// library: filling them is proportional to the catalogue, so it runs after
// the server listens, in chunks (store.RegisterBackfill). The member
// triggers maintain everything derived from a member row (counts, facets,
// saved keywords, rule facts, the presence epoch), so a chunk only inserts
// the member and link rows its range is missing. Rows a trigger wrote first
// are current and are kept.
//
// Until every backfill is done the index is incomplete, and Ready says so:
// readers show what v0.4.1 showed, no network rows.

const (
	membersBackfill = "network_index_members_backfill"
	// backfillTitles is the most catalogue titles one member chunk covers.
	backfillTitles = 2000
	// backfillLinks is the most membership rows one link chunk covers.
	backfillLinks = 2000
)

var backfills = struct {
	sync.Mutex
	components []string
}{components: []string{membersBackfill}}

func init() {
	store.RegisterBackfill(membersBackfill, "network_index", 1, memberChunk(store.SQLite), memberChunk(store.Postgres))
}

// Ready reports whether every network index backfill is complete.
func Ready(ctx context.Context, db *sql.DB) bool {
	backfills.Lock()
	components := append([]string(nil), backfills.components...)
	backfills.Unlock()
	for _, component := range components {
		if ready, err := store.Applied(ctx, db, component, 1); err != nil || !ready {
			return false
		}
	}
	return true
}

// memberChunk inserts the member rows of the next range of catalogue keys.
func memberChunk(d store.Dialect) store.BackfillChunk {
	return func(ctx context.Context, tx *sql.Tx, cursor string) (string, bool, error) {
		var low int64 = -1 << 63
		if cursor != "" {
			parsed, err := strconv.ParseInt(cursor, 10, 64)
			if err != nil {
				return "", false, err
			}
			low = parsed
		}
		var high int64
		err := tx.QueryRowContext(ctx, "SELECT key FROM catalog_titles WHERE key>? ORDER BY key LIMIT 1 OFFSET ?",
			low, store.ChunkRows(ctx, backfillTitles)-1).Scan(&high)
		last := errors.Is(err, sql.ErrNoRows)
		if err != nil && !last {
			return "", false, err
		}
		where, args := "t.key>?", []any{low}
		if !last {
			where, args = where+" AND t.key<=?", append(args, high)
		}
		if d == store.Postgres {
			// The member triggers lock a show's title row before they write
			// its members. Hold the range's rows the same way, so no write
			// slips between what this chunk reads and what it inserts.
			if _, err := tx.ExecContext(ctx, "SELECT 1 FROM catalog_titles t WHERE "+where+
				" AND t.type='show' ORDER BY t.key FOR SHARE", args...); err != nil {
				return "", false, err
			}
		}
		if _, err := tx.ExecContext(ctx, projection+memberRowsMatching(studioJoin, where, "")+memberIgnore,
			append(append(append([]any(nil), args...), args...), args...)...); err != nil {
			return "", false, err
		}
		if last {
			return "", true, nil
		}
		return strconv.FormatInt(high, 10), false, nil
	}
}

// registerScopeBackfill registers the backfill of the links of one scope,
// which reads table in the order of its primary key, order.
func registerScopeBackfill(component, name, table, order, insert string) {
	backfills.Lock()
	backfills.components = append(backfills.components, component)
	backfills.Unlock()
	columns := strings.Split(order, ",")
	chunk := func(d store.Dialect) store.BackfillChunk {
		return func(ctx context.Context, tx *sql.Tx, cursor string) (string, bool, error) {
			var low []any
			if cursor != "" {
				if err := decodeCursor(cursor, &low); err != nil || len(low) != len(columns) {
					return "", false, errors.Join(errors.New("networkindex: bad backfill cursor "+cursor), err)
				}
			}
			tuple := "(" + order + ")"
			marks := "(" + strings.TrimSuffix(strings.Repeat("?,", len(columns)), ",") + ")"
			where, args := "1=1", []any(nil)
			if low != nil {
				where, args = tuple+">"+marks, low
			}
			high := make([]any, len(columns))
			targets := make([]any, len(columns))
			for i := range high {
				targets[i] = &high[i]
			}
			err := tx.QueryRowContext(ctx, "SELECT "+order+" FROM "+table+" WHERE "+where+" ORDER BY "+order+" LIMIT 1 OFFSET ?",
				append(append([]any(nil), args...), store.ChunkRows(ctx, backfillLinks)-1)...).Scan(targets...)
			last := errors.Is(err, sql.ErrNoRows)
			if err != nil && !last {
				return "", false, err
			}
			if !last {
				for i, v := range high {
					if b, ok := v.([]byte); ok {
						high[i] = string(b)
					}
				}
				where, args = where+" AND "+tuple+"<="+marks, append(args, high...)
			}
			if d == store.Postgres {
				// The scope's triggers write a link when its row changes.
				// Hold the range's rows so none changes between what this
				// chunk reads and what it inserts.
				if _, err := tx.ExecContext(ctx, "SELECT 1 FROM "+table+" WHERE "+where+" ORDER BY "+order+" FOR SHARE", args...); err != nil {
					return "", false, err
				}
			}
			if _, err := tx.ExecContext(ctx, strings.Replace(insert, "$range", where, 1), args...); err != nil {
				return "", false, err
			}
			if last {
				return "", true, nil
			}
			next, err := json.Marshal(high)
			return string(next), false, err
		}
	}
	store.RegisterBackfill(component, name, 1, chunk(store.SQLite), chunk(store.Postgres))
}

// decodeCursor reads a cursor of key values, keeping whole numbers whole.
func decodeCursor(cursor string, values *[]any) error {
	decoder := json.NewDecoder(strings.NewReader(cursor))
	decoder.UseNumber()
	if err := decoder.Decode(values); err != nil {
		return err
	}
	for i, v := range *values {
		if n, ok := v.(json.Number); ok {
			if whole, err := n.Int64(); err == nil {
				(*values)[i] = whole
			} else if real, err := n.Float64(); err == nil {
				(*values)[i] = real
			}
		}
	}
	return nil
}
