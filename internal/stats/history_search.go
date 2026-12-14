package stats

import (
	"context"
	"database/sql/driver"
	"strings"

	"github.com/braedonsaunders/ether/internal/namematch"
	"github.com/braedonsaunders/ether/internal/store"
	"modernc.org/sqlite"
)

const historySearchLimit = 500

// Use the values recorded on the play as dimension keys. A current catalogue
// or account ID alone loses titles with key zero and conflates renamed labels.
var historyDimensions = [...]struct{ name, expr string }{
	{"viewer", "username"},
	{"title", "title"},
	{"device", `(device || ' ' || platform || ' ' || decision)`},
	{"channel", `(channel_number || ' ' || channel_name || ' ' || live_source_name || ' ' || live_login_label)`},
}

func init() {
	var schema strings.Builder
	for _, dimension := range historyDimensions {
		schema.WriteString(`CREATE INDEX stats_history_search_` + dimension.name + ` ON stats_plays(` + dimension.expr + `,started DESC);` + "\n")
	}
	store.Register("stats", 31, schema.String())
	store.RegisterDialect("stats", 31, store.Postgres, schema.String()+namematch.PostgresFoldFunction())
	// Only fallback queries call this. SQLite schema and writes use built-ins.
	sqlite.MustRegisterDeterministicScalarFunction("namematch_fold", 1, func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
		if label, ok := args[0].(string); ok {
			return namematch.Fold(label), nil
		}
		return nil, nil
	})
}

// historyLabels jumps between distinct indexed keys. SELECT DISTINCT on the
// play table would still walk every index entry, including repeated plays.
func historyLabels(expr string) string {
	return `WITH RECURSIVE labels(value) AS (
		SELECT (SELECT ` + expr + ` FROM stats_plays WHERE ` + expr + ` > '' ORDER BY ` + expr + ` LIMIT 1)
		UNION ALL
		SELECT (SELECT ` + expr + ` FROM stats_plays WHERE ` + expr + ` > labels.value ORDER BY ` + expr + ` LIMIT 1)
		FROM labels WHERE labels.value IS NOT NULL
	) SELECT value FROM labels WHERE value IS NOT NULL`
}

func historySearch(ctx context.Context, db historyReader, d store.Dialect, needle string) (string, []any, error) {
	var terms []string
	var args []any
	for _, dimension := range historyDimensions {
		labels := historyLabels(dimension.expr)
		matches, err := matchHistoryLabels(ctx, db, labels, needle)
		if err != nil {
			return "", nil, err
		}
		switch {
		case len(matches) > historySearchLimit:
			// Only the overflowing dimension falls back to SQL folding. Its
			// membership set still comes from distinct labels, not whole plays.
			terms = append(terms, dimension.expr+` IN (`+labels+` AND `+store.Contains(d, "namematch_fold(value)", "?")+`)`)
			args = append(args, needle)
		case len(matches) > 0:
			terms = append(terms, dimension.expr+` IN (`+store.Placeholders(len(matches))+`)`)
			args = append(args, matches...)
		}
	}
	if len(terms) == 0 {
		return "1=0", nil, nil
	}
	return "(" + strings.Join(terms, " OR ") + ")", args, nil
}

func matchHistoryLabels(ctx context.Context, db historyReader, query, needle string) ([]any, error) {
	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var matches []any
	for rows.Next() {
		var label string
		if err := rows.Scan(&label); err != nil {
			return nil, err
		}
		if strings.Contains(namematch.Fold(label), needle) {
			matches = append(matches, label)
			if len(matches) > historySearchLimit {
				break
			}
		}
	}
	return matches, rows.Err()
}
