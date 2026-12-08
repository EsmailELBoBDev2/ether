package store

import (
	"database/sql/driver"
	"fmt"
	"strings"

	"modernc.org/sqlite"
)

// SQLiteNonASCIIGlob matches any string containing at least one non-ASCII
// Unicode code point (U+0080..U+10FFFF). SQLite evaluates GLOB in C, so
// pairing it with unicode_lower(col) both rejects ASCII rows before crossing
// into Go and enables partial expression indexes defined with the exact same
// WHERE predicate.
const SQLiteNonASCIIGlob = "*[\u0080-\U0010ffff]*"

func init() {
	// Keep SQLite's built-in C lower() untouched so ASCII queries and existing
	// LOWER() expression indexes incur zero Go callback overhead and zero
	// startup REINDEX cost. Register a separate deterministic Unicode folder
	// used only when a SQLite query carries a non-ASCII needle.
	sqlite.MustRegisterDeterministicScalarFunction("unicode_lower", 1, func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
		switch v := args[0].(type) {
		case nil:
			return nil, nil
		case string:
			return strings.ToLower(v), nil
		case []byte:
			return strings.ToLower(string(v)), nil
		default:
			return strings.ToLower(fmt.Sprint(v)), nil
		}
	})
}

// IsASCII reports whether every byte in s is in the 7-bit ASCII range.
func IsASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

// FoldEqSQL returns a case-insensitive equality predicate for col against a
// pre-lowercased needle bound to one '?' placeholder. PostgreSQL and ASCII
// needles on SQLite emit LOWER(col)=?; non-ASCII needles on SQLite emit a
// GLOB-guarded unicode_lower(col)=? predicate.
func FoldEqSQL(d Dialect, col, foldedNeedle string) string {
	return FoldEqExpr(d, col, foldedNeedle, "?")
}

// FoldEqExpr is FoldEqSQL with an explicit placeholder (for example "?3").
func FoldEqExpr(d Dialect, col, foldedNeedle, placeholder string) string {
	if d == Postgres || IsASCII(foldedNeedle) {
		return "LOWER(" + col + ")=" + placeholder
	}
	return "(" + col + " GLOB '" + SQLiteNonASCIIGlob + "' AND unicode_lower(" + col + ")=" + placeholder + ")"
}

// FoldLikeSQL returns a case-insensitive LIKE ... ESCAPE '\' predicate for col
// against a pre-lowercased LIKE pattern bound to one '?' placeholder.
func FoldLikeSQL(d Dialect, col, foldedPattern string) string {
	if d == Postgres || IsASCII(foldedPattern) {
		return `LOWER(` + col + `) LIKE ? ESCAPE '\'`
	}
	return `(` + col + ` GLOB '` + SQLiteNonASCIIGlob + `' AND unicode_lower(` + col + `) LIKE ? ESCAPE '\')`
}

// FoldContainsExpr returns a case-insensitive substring predicate for col
// against a pre-lowercased needle bound to placeholder.
func FoldContainsExpr(d Dialect, col, foldedNeedle, placeholder string) string {
	if d == Postgres || IsASCII(foldedNeedle) {
		return Contains(d, "LOWER("+col+")", placeholder)
	}
	return "(" + col + " GLOB '" + SQLiteNonASCIIGlob + "' AND " + Contains(d, "unicode_lower("+col+")", placeholder) + ")"
}

// FoldPrefixRangeSQL returns a case-insensitive prefix range predicate
// (>= loPlaceholder AND < hiPlaceholder) for col against a pre-lowercased prefix.
func FoldPrefixRangeSQL(d Dialect, col, foldedPrefix, loPlaceholder, hiPlaceholder string) string {
	if d == Postgres || IsASCII(foldedPrefix) {
		return "lower(" + col + ")>=" + loPlaceholder + " AND lower(" + col + ")<" + hiPlaceholder
	}
	return "(" + col + " GLOB '" + SQLiteNonASCIIGlob + "' AND unicode_lower(" + col + ")>=" + loPlaceholder + " AND unicode_lower(" + col + ")<" + hiPlaceholder + ")"
}

// FoldInSQL returns a case-insensitive membership predicate for col against
// pre-lowercased values, along with the ordered bind arguments matching its
// placeholders.
func FoldInSQL(d Dialect, col string, foldedVals []string) (string, []any) {
	if len(foldedVals) == 0 {
		return "0=1", nil
	}
	if d == Postgres {
		args := make([]any, len(foldedVals))
		for i, v := range foldedVals {
			args[i] = v
		}
		return "LOWER(" + col + ") IN (" + Placeholders(len(foldedVals)) + ")", args
	}
	var asciiArgs, nonASCIIArgs []any
	for _, v := range foldedVals {
		if IsASCII(v) {
			asciiArgs = append(asciiArgs, v)
		} else {
			nonASCIIArgs = append(nonASCIIArgs, v)
		}
	}
	if len(nonASCIIArgs) == 0 {
		return "LOWER(" + col + ") IN (" + Placeholders(len(asciiArgs)) + ")", asciiArgs
	}
	uPred := "unicode_lower(" + col + ") IN (" + Placeholders(len(nonASCIIArgs)) + ")"
	if len(nonASCIIArgs) == 1 {
		uPred = "unicode_lower(" + col + ")=?"
	}
	nonASCIIPred := "(" + col + " GLOB '" + SQLiteNonASCIIGlob + "' AND " + uPred + ")"
	if len(asciiArgs) == 0 {
		return nonASCIIPred, nonASCIIArgs
	}
	args := make([]any, 0, len(asciiArgs)+len(nonASCIIArgs))
	args = append(args, asciiArgs...)
	args = append(args, nonASCIIArgs...)
	return "(LOWER(" + col + ") IN (" + Placeholders(len(asciiArgs)) + ") OR " + nonASCIIPred + ")", args
}
