package livetv

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"slices"
	"strconv"
	"strings"

	"github.com/braedonsaunders/ether/internal/contentrating"
	"github.com/braedonsaunders/ether/internal/store"
	"modernc.org/sqlite"
)

const catchUpRatingSchema = `CREATE TABLE livetv_catchup_ratings (
	label TEXT PRIMARY KEY, level INTEGER NOT NULL
);`

const catchUpRatingsComponent = "livetv_catchup_ratings"

func init() {
	const component = catchUpRatingsComponent
	store.RegisterAfter(component, "livetv")
	store.Register(component, 1, catchUpRatingSchema)
	store.RegisterLocalTable(component)
	// The level a label is stored with. Until SQLite has collected the
	// labels of a guide it already held, a reader computes it (catchUpRated).
	sqlite.MustRegisterDeterministicScalarFunction("livetv_rating_level", 1, func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
		// A label is stored as the text database/sql reads it as.
		var label string
		switch value := args[0].(type) {
		case string:
			label = value
		case []byte:
			label = string(value)
		case int64:
			label = strconv.FormatInt(value, 10)
		case float64:
			label = strconv.FormatFloat(value, 'g', -1, 64)
		}
		return int64(contentrating.EnforceLevelOf(label)), nil
	})
	// The table is created at once. The labels of the guide a server already
	// holds are collected a page at a time after it listens, so an upgrade
	// starts in the same time whatever the size of the guide. A guide import
	// records the labels of what it writes, as before. Until the last page
	// a reader works the level out for itself (catchUpRated).
	store.RegisterSQLiteChunks(component, 1, func(ctx context.Context, tx *sql.Tx, cursor string) (string, bool, error) {
		if cursor == "" {
			_, err := tx.ExecContext(ctx, catchUpRatingSchema)
			return "0", false, err
		}
		after, err := strconv.ParseInt(cursor, 10, 64)
		if err != nil {
			return cursor, false, err
		}
		last, more, err := guideUpgradePageEnd(ctx, tx, after)
		if err != nil {
			return cursor, false, err
		}
		rating := guideItemRating(store.SQLite)
		query, args := "SELECT DISTINCT "+rating+" FROM livetv_programmes p WHERE p.rowid>?", []any{after}
		if more {
			query, args = query+" AND p.rowid<=?", append(args, last)
		}
		if err := collectCatchUpRatings(ctx, tx, query+" AND "+rating+"<>''", args...); err != nil {
			return cursor, false, err
		}
		return strconv.FormatInt(last, 10), !more, nil
	})
	store.RegisterPostgresApply(component, 1, func(ctx context.Context, tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, catchUpRatingSchema); err != nil {
			return err
		}
		return backfillCatchUpRatings(ctx, tx, store.Postgres)
	})
	store.RegisterRestore(component, func(ctx context.Context, _ *sql.Tx) (func(context.Context, *sql.Tx) error, error) {
		d := store.RestoreDialect(ctx)
		return func(ctx context.Context, tx *sql.Tx) error {
			return backfillCatchUpRatings(ctx, tx, d)
		}, nil
	})
}

func guideItemRating(d store.Dialect) string {
	if d == store.Postgres {
		return "(CAST(p.data AS json)->'item'->>'rating')"
	}
	return "json_extract(p.data,'$.item.rating')"
}

// catchUpRated is the condition that a guide certification is known and no
// higher than a level, which the caller binds. It reads the stored levels.
// While an upgraded SQLite server is still collecting the labels of its
// guide it computes the same level instead, so no airing is left out.
func (s *Service) catchUpRated(ctx context.Context, dialect store.Dialect, rating string) string {
	if dialect == store.SQLite {
		if collected, err := store.Applied(ctx, s.o.DB, catchUpRatingsComponent, 1); err != nil || !collected {
			return "livetv_rating_level(" + rating + ") BETWEEN 1 AND ?"
		}
	}
	return "EXISTS (SELECT 1 FROM livetv_catchup_ratings r WHERE r.label=" + rating + " AND r.level>0 AND r.level<=?)"
}

func backfillCatchUpRatings(ctx context.Context, tx *sql.Tx, d store.Dialect) error {
	rating := guideItemRating(d)
	return collectCatchUpRatings(ctx, tx, "SELECT DISTINCT "+rating+" FROM livetv_programmes p WHERE "+rating+"<>''")
}

// collectCatchUpRatings records the certification labels a query returns.
func collectCatchUpRatings(ctx context.Context, tx *sql.Tx, query string, args ...any) error {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	var labels []string
	for rows.Next() {
		var label string
		if err = rows.Scan(&label); err != nil {
			break
		}
		labels = append(labels, label)
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	if err != nil {
		return err
	}
	return writeCatchUpRatings(ctx, tx, labels)
}

func writeCatchUpRatings(ctx context.Context, tx *sql.Tx, labels []string) error {
	// Drive inserts in the same order for simultaneous guide imports.
	slices.Sort(labels)
	for batch := range slices.Chunk(slices.Compact(labels), 100) {
		values := make([]string, 0, len(batch))
		args := make([]any, 0, len(batch)*2)
		for _, label := range batch {
			values = append(values, "(?,?)")
			args = append(args, label, int(contentrating.EnforceLevelOf(label)))
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO livetv_catchup_ratings(label,level) VALUES "+strings.Join(values, ",")+" ON CONFLICT(label) DO NOTHING", args...); err != nil {
			return err
		}
	}
	return nil
}
