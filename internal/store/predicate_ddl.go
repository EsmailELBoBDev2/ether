package store

import (
	"database/sql/driver"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

var sqlRelation = regexp.MustCompile(`(?i)\b(?:FROM|JOIN)\s+([a-z_][a-z_0-9]*)`)

// PredicateRelations describes unquoted relation references in compiled SQL.
// Bind values and string literals cannot declare trigger dependencies.
func PredicateRelations(predicate string) []string {
	seen := make(map[string]bool)
	var out []string
	for _, chunk := range splitSQL(predicate) {
		if !chunk.code {
			continue
		}
		for _, match := range sqlRelation.FindAllStringSubmatch(chunk.text, -1) {
			name := strings.ToLower(match[1])
			if !seen[name] {
				seen[name] = true
				out = append(out, name)
			}
		}
	}
	return out
}

// PredicateDDL binds a host-compiled SQL expression for a trigger definition,
// where both engines require constants instead of placeholders.
func PredicateDDL(d Dialect, predicate string, args []any) (string, error) {
	var out strings.Builder
	pos := 0
	for _, chunk := range splitSQL(predicate) {
		if !chunk.code {
			out.WriteString(chunk.text)
			continue
		}
		for _, ch := range chunk.text {
			if ch != '?' {
				out.WriteRune(ch)
				continue
			}
			if pos >= len(args) {
				return "", fmt.Errorf("predicate has more placeholders than arguments")
			}
			arg, err := driver.DefaultParameterConverter.ConvertValue(args[pos])
			if err != nil {
				return "", err
			}
			pos++
			switch v := arg.(type) {
			case string:
				if strings.ContainsRune(v, 0) {
					return "", fmt.Errorf("predicate text contains a null byte")
				}
				if d == Postgres {
					out.WriteString("E")
					v = strings.ReplaceAll(v, "\\", "\\\\")
				}
				out.WriteString("'" + strings.ReplaceAll(v, "'", "''") + "'")
			case int64:
				out.WriteString(strconv.FormatInt(v, 10))
			case float64:
				out.WriteString(strconv.FormatFloat(v, 'g', -1, 64))
			case bool:
				if v {
					out.WriteString("TRUE")
				} else {
					out.WriteString("FALSE")
				}
			case nil:
				out.WriteString("NULL")
			default:
				return "", fmt.Errorf("unsupported predicate argument %T", arg)
			}
		}
	}
	if pos != len(args) {
		return "", fmt.Errorf("predicate has unused arguments")
	}
	return out.String(), nil
}
