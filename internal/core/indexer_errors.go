package core

import (
	"fmt"
	"slices"
	"strings"
	"unicode"
)

// IndexersPausedError means no indexer answered during source resolution.
// Names contains only the owner-configured display labels. Keep them off
// Error so wrapped errors and operational logs never expose them.
type IndexersPausedError struct {
	Names []string
}

func (*IndexersPausedError) Error() string { return "indexer_paused" }
func (*IndexersPausedError) Unwrap() error { return ErrSourceUnavailable }

// IndexerBudgetError carries configured display names separately from the cause.
type IndexerBudgetError struct {
	Names []string
	Cause error
}

func (*IndexerBudgetError) Error() string   { return ErrBudgetExhausted.Error() }
func (e *IndexerBudgetError) Unwrap() error { return e.Cause }

// IndexerBudgetNames collects names across parallel searches and candidate attempts.
func IndexerBudgetNames(err error) []string {
	var names []string
	var visit func(error)
	visit = func(err error) {
		switch e := err.(type) {
		case *IndexerBudgetError:
			for _, name := range e.Names {
				if name = IndexerDisplayLabel(name); name != "" {
					names = append(names, name)
				}
			}
			visit(e.Cause)
		case interface{ Unwrap() []error }:
			for _, cause := range e.Unwrap() {
				visit(cause)
			}
		case interface{ Unwrap() error }:
			visit(e.Unwrap())
		}
	}
	visit(err)
	slices.Sort(names)
	return slices.Compact(names)
}

func IndexerDisplayLabel(name string) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, name))
}

// FormatIndexerBudget renders only the display names, with no provider error text.
func FormatIndexerBudget(err error, unnamed, named string) string {
	names := IndexerBudgetNames(err)
	if len(names) == 0 {
		return unnamed
	}
	for i, name := range names {
		names[i] = fmt.Sprintf(named, name)
	}
	return strings.Join(names, ", ")
}
