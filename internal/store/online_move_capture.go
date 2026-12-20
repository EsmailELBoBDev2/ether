package store

import (
	"context"
	"database/sql"
	"encoding/hex"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// Change capture for an online move (online_move.go).
//
// While the move copies, SQLite stays the live store. Every copied table
// gets three AFTER triggers that append the primary key of each row an
// INSERT, UPDATE or DELETE touched to ether_move_journal, in the writer's
// own transaction: a write that rolls back leaves no entry, and every code
// path is covered, including rows written by other triggers and by foreign
// key actions. An UPDATE that changes the key records the old and the new
// key. INSERT OR REPLACE and UPDATE OR REPLACE delete rows that conflict on
// another UNIQUE index without firing DELETE triggers, so a table with such
// an index also gets BEFORE INSERT/UPDATE triggers that record the keys of
// the rows that conflict. The replay reads each recorded key's current row
// and writes it to PostgreSQL, or deletes it there when the row is gone, so
// the order and number of entries do not matter, only that every changed
// key is recorded.
//
// Keys are recorded with quote(): an SQL literal that never fails for any
// value (json_array would refuse a BLOB and fail the application's write).

const (
	moveJournal       = "ether_move_journal"
	moveTriggerPrefix = "ether_move_"
)

func init() {
	RegisterLocalTable(moveJournal)
}

// captureTrigger names one of a table's capture triggers.
func captureTrigger(kind, table string) string {
	return moveTriggerPrefix + kind + "_" + table
}

// keyExpr is the journal key of the row ref ("NEW" or "OLD", or "" for a
// column of the table itself).
func keyExpr(ref string, cols []string) string {
	parts := make([]string, len(cols))
	for i, c := range cols {
		col := quoteIdent(c)
		if ref != "" {
			col = ref + "." + col
		}
		parts[i] = "quote(" + col + ")"
	}
	return strings.Join(parts, "||','||")
}

// captureDDL is the statements that install a table's capture triggers.
func captureDDL(t *moveTable) []string {
	name := quoteIdent(t.name)
	lit := "'" + strings.ReplaceAll(t.name, "'", "''") + "'"
	ins := `INSERT INTO ` + moveJournal + `(tbl,k) VALUES(` + lit + `,`
	same := make([]string, len(t.pkCols))
	for i, c := range t.pkCols {
		same[i] = "OLD." + quoteIdent(c) + " IS NEW." + quoteIdent(c)
	}
	out := []string{
		`CREATE TRIGGER ` + quoteIdent(captureTrigger("i", t.name)) + ` AFTER INSERT ON ` + name + ` BEGIN ` + ins + keyExpr("NEW", t.pkCols) + `); END`,
		`CREATE TRIGGER ` + quoteIdent(captureTrigger("u", t.name)) + ` AFTER UPDATE ON ` + name + ` BEGIN ` + ins + keyExpr("OLD", t.pkCols) + `); ` +
			`INSERT INTO ` + moveJournal + `(tbl,k) SELECT ` + lit + `,` + keyExpr("NEW", t.pkCols) + ` WHERE NOT (` + strings.Join(same, " AND ") + `); END`,
		`CREATE TRIGGER ` + quoteIdent(captureTrigger("d", t.name)) + ` AFTER DELETE ON ` + name + ` BEGIN ` + ins + keyExpr("OLD", t.pkCols) + `); END`,
	}
	if len(t.uniques) > 0 {
		var match []string
		for _, u := range t.uniques {
			eq := make([]string, len(u))
			for i, c := range u {
				eq[i] = quoteIdent(c) + "=NEW." + quoteIdent(c)
			}
			match = append(match, "("+strings.Join(eq, " AND ")+")")
		}
		conflicts := `INSERT INTO ` + moveJournal + `(tbl,k) SELECT ` + lit + `,` + keyExpr("", t.pkCols) + ` FROM ` + name + ` WHERE ` + strings.Join(match, " OR ") + `; END`
		out = append(out,
			`CREATE TRIGGER `+quoteIdent(captureTrigger("ri", t.name))+` BEFORE INSERT ON `+name+` BEGIN `+conflicts,
			`CREATE TRIGGER `+quoteIdent(captureTrigger("ru", t.name))+` BEFORE UPDATE ON `+name+` BEGIN `+conflicts)
	}
	return out
}

// captureBatch bounds the schema statements one SQLite write of the
// capture's install or removal runs. A server has hundreds of tables and
// three to five triggers each: in one write they held the application's
// writer for over ten seconds, and its writes failed waiting for it.
const captureBatch = 48

// installCapture creates the journal, then every copied table's triggers,
// a few tables per write. Every trigger exists before the copy reads a
// row; what the triggers record before that is replayed harmlessly (the
// replay reads each key's current row). It returns the journal position
// the copy starts after.
func installCapture(ctx context.Context, db *sql.DB, tables []*moveTable) (int64, error) {
	if err := removeCapture(ctx, db); err != nil {
		return 0, err
	}
	if err := RunBackgroundTx(ctx, db, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `CREATE TABLE `+moveJournal+`(seq INTEGER PRIMARY KEY AUTOINCREMENT, tbl TEXT NOT NULL, k TEXT NOT NULL)`)
		return err
	}); err != nil {
		return 0, err
	}
	for start := 0; start < len(tables); {
		end, statements := start, 0
		for end < len(tables) && (end == start || statements+len(captureDDL(tables[end])) <= captureBatch) {
			statements += len(captureDDL(tables[end]))
			end++
		}
		if err := RunBackgroundTx(ctx, db, func(tx *sql.Tx) error {
			for _, t := range tables[start:end] {
				for _, stmt := range captureDDL(t) {
					if _, err := tx.ExecContext(ctx, stmt); err != nil {
						return fmt.Errorf("capture changes to %s: %w", t.name, err)
					}
				}
			}
			return nil
		}); err != nil {
			return 0, err
		}
		start = end
	}
	var head int64
	err := db.QueryRowContext(ctx, `SELECT COALESCE(MAX(seq),0) FROM `+moveJournal).Scan(&head)
	return head, err
}

// removeCapture drops every capture trigger, a batch per write, and then
// the journal.
func removeCapture(ctx context.Context, db *sql.DB) error {
	for {
		var names []string
		err := RunBackgroundTx(ctx, db, func(tx *sql.Tx) error {
			rows, err := tx.QueryContext(ctx, `SELECT name FROM sqlite_master WHERE type='trigger' AND name LIKE 'ether\_move\_%' ESCAPE '\' LIMIT ?`, captureBatch)
			if err != nil {
				return err
			}
			for rows.Next() {
				var name string
				if err := rows.Scan(&name); err != nil {
					rows.Close()
					return err
				}
				names = append(names, name)
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return err
			}
			for _, name := range names {
				if _, err := tx.ExecContext(ctx, `DROP TRIGGER IF EXISTS `+quoteIdent(name)); err != nil {
					return err
				}
			}
			if len(names) == 0 {
				_, err = tx.ExecContext(ctx, `DROP TABLE IF EXISTS `+moveJournal)
			}
			return err
		})
		if err != nil || len(names) == 0 {
			return err
		}
	}
}

// MoveCaptureInstalled reports whether db (SQLite) still holds an online
// move's change capture.
func MoveCaptureInstalled(ctx context.Context, db *sql.DB) (bool, error) {
	if DialectOf(db) != SQLite {
		return false, nil
	}
	var n int
	err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE name=? OR (type='trigger' AND name LIKE 'ether\_move\_%' ESCAPE '\')`, moveJournal).Scan(&n)
	return n > 0, err
}

// RemoveMoveCapture drops an online move's change capture from SQLite: a
// move that failed or was abandoned, or a backup restored from the middle
// of one. A server that is not moving calls it at start.
func RemoveMoveCapture(ctx context.Context, db *sql.DB) error {
	installed, err := MoveCaptureInstalled(ctx, db)
	if err != nil || !installed {
		return err
	}
	return removeCapture(ctx, db)
}

// captureIntact reports whether every trigger the move installed is still
// there. A table rebuilt during the move (a schema change that copies the
// table) loses its triggers, and its later changes would go unrecorded.
func captureIntact(ctx context.Context, q queryer, tables []*moveTable) error {
	present := map[string]bool{}
	rows, err := q.QueryContext(ctx, `SELECT name FROM sqlite_master WHERE type='trigger' AND name LIKE 'ether\_move\_%' ESCAPE '\'`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			return err
		}
		present[name] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, t := range tables {
		kinds := []string{"i", "u", "d"}
		if len(t.uniques) > 0 {
			kinds = append(kinds, "ri", "ru")
		}
		for _, k := range kinds {
			if !present[captureTrigger(k, t.name)] {
				return fmt.Errorf("%w: changes to %s are no longer recorded", ErrMoveCaptureLost, t.name)
			}
		}
	}
	return nil
}

// parseKey reads a journal key: SQL literals (quote() output) separated by
// commas.
func parseKey(s string) ([]any, error) {
	var out []any
	i := 0
	for {
		if i >= len(s) {
			return nil, fmt.Errorf("store: malformed journal key %q", s)
		}
		switch {
		case strings.HasPrefix(s[i:], "NULL"):
			out = append(out, nil)
			i += 4
		case s[i] == '\'':
			var b strings.Builder
			j := i + 1
			for {
				if j >= len(s) {
					return nil, fmt.Errorf("store: malformed journal key %q", s)
				}
				if s[j] == '\'' {
					if j+1 < len(s) && s[j+1] == '\'' {
						b.WriteByte('\'')
						j += 2
						continue
					}
					break
				}
				b.WriteByte(s[j])
				j++
			}
			out = append(out, b.String())
			i = j + 1
		case (s[i] == 'X' || s[i] == 'x') && i+1 < len(s) && s[i+1] == '\'':
			end := strings.IndexByte(s[i+2:], '\'')
			if end < 0 {
				return nil, fmt.Errorf("store: malformed journal key %q", s)
			}
			b, err := hex.DecodeString(s[i+2 : i+2+end])
			if err != nil {
				return nil, err
			}
			out = append(out, b)
			i += 3 + end
		default:
			j := i
			for j < len(s) && s[j] != ',' {
				j++
			}
			lit := s[i:j]
			if n, err := strconv.ParseInt(lit, 10, 64); err == nil {
				out = append(out, n)
			} else if f, err := strconv.ParseFloat(lit, 64); err == nil {
				out = append(out, f)
			} else {
				return nil, fmt.Errorf("store: malformed journal key %q", s)
			}
			i = j
		}
		if i == len(s) {
			return out, nil
		}
		if s[i] != ',' {
			return nil, fmt.Errorf("store: malformed journal key %q", s)
		}
		i++
	}
}

// formatKey writes key values in parseKey's format. It is the canonical
// form of a key in memory and in the PostgreSQL side tables.
func formatKey(vals []any) string {
	var b strings.Builder
	for i, v := range vals {
		if i > 0 {
			b.WriteByte(',')
		}
		switch x := v.(type) {
		case nil:
			b.WriteString("NULL")
		case int64:
			b.WriteString(strconv.FormatInt(x, 10))
		case int32:
			b.WriteString(strconv.FormatInt(int64(x), 10))
		case int:
			b.WriteString(strconv.Itoa(x))
		case bool:
			if x {
				b.WriteString("1")
			} else {
				b.WriteString("0")
			}
		case float64:
			if math.Trunc(x) == x && math.Abs(x) < 1<<53 {
				b.WriteString(strconv.FormatFloat(x, 'f', 1, 64))
			} else {
				b.WriteString(strconv.FormatFloat(x, 'g', -1, 64))
			}
		case []byte:
			b.WriteString("X'" + strings.ToUpper(hex.EncodeToString(x)) + "'")
		case string:
			b.WriteString("'" + strings.ReplaceAll(x, "'", "''") + "'")
		default:
			b.WriteString("'" + strings.ReplaceAll(fmt.Sprint(x), "'", "''") + "'")
		}
	}
	return b.String()
}
