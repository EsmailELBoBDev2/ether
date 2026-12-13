package frontend

import (
	"context"
	"strings"

	"github.com/braedonsaunders/ether/internal/core"
)

// ExternalRating is one provider score a client can name. Score is 0–100.
// Display is the source's own scale ("8.2", "94%"). Votes is zero when the
// provider did not report a count.
type ExternalRating struct {
	Source, Name, Display string
	Score                 float64
	Votes                 int64
}

// DetailFacts is per-viewer detail copy and provider ratings for one title.
// Header is empty when micro-reasons are off or the taste model is too thin
// to state a match. RatingsKnown means the ratings provider is on: Community
// and Critic are nil when that source has no cached value, and callers must
// not substitute the catalogue score. Community is 0–10. Critic is 0–100.
type DetailFacts struct {
	Header       string
	RatingsKnown bool
	Community    *float64
	Critic       *float64
	Sources      []ExternalRating
}

// DetailFactsSource is optional. Experience implementations that do not
// personalize detail copy leave the interface unimplemented.
type DetailFactsSource interface {
	DetailFacts(context.Context, *core.Viewer, core.Title) DetailFacts
	PageRatings(context.Context, *core.Viewer, []core.Title) map[core.RatingKey]DetailFacts
}

// TitleDetail is read-only, title-scoped enrichment supplied by an installed
// plugin. It is requested only while rendering an item detail page; callers
// may render its categories and descriptions in an overview or as structured
// client data without changing the media server's stored metadata.
type TitleDetail struct {
	Key        string                `json:"key"`
	Title      string                `json:"title"`
	Summary    string                `json:"summary,omitempty"`
	Source     string                `json:"source,omitempty"`
	UpdatedAt  string                `json:"updatedAt,omitempty"`
	Categories []TitleDetailCategory `json:"categories,omitempty"`
}

type TitleDetailCategory struct {
	Key      string            `json:"key"`
	Name     string            `json:"name"`
	Severity string            `json:"severity,omitempty"`
	Items    []TitleDetailItem `json:"items,omitempty"`
}

type TitleDetailItem struct {
	Text    string `json:"text"`
	Spoiler bool   `json:"spoiler,omitempty"`
}

// TitleDetailSource is optional and is consulted only for single-title detail
// responses. Implementations should return cached data quickly.
type TitleDetailSource interface {
	TitleDetails(context.Context, *core.Viewer, core.Title) []TitleDetail
}

// TitleDetailOverview formats plugin detail data as one short line per
// detail for media server clients that render the Overview field as plain
// text: the detail's title and each category's level, e.g.
// "Parents Guide: Severe violence & gore · Moderate sex & nudity".
// Individual items are never included: plain-text clients cannot hide
// spoilers, and the full list belongs in clients that render it (Vela).
func TitleDetailOverview(details []TitleDetail) string {
	const maxLine = 300
	lines := make([]string, 0, len(details))
	for _, detail := range details {
		title := strings.TrimSpace(detail.Title)
		if title == "" {
			continue
		}
		parts := make([]string, 0, len(detail.Categories))
		for _, category := range detail.Categories {
			name := strings.TrimSpace(category.Name)
			severity := strings.TrimSpace(category.Severity)
			if name == "" || severity == "" || strings.EqualFold(severity, "none") || strings.EqualFold(severity, "unknown") {
				continue
			}
			parts = append(parts, severity+" "+strings.ToLower(name))
		}
		if len(parts) == 0 {
			continue
		}
		line := title + ": " + strings.Join(parts, " · ")
		if r := []rune(line); len(r) > maxLine {
			line = string(r[:maxLine-1]) + "…"
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}

// AppendTitleDetailOverview adds the compact guide block after existing
// overview text and leaves the source string untouched when no detail exists.
func AppendTitleDetailOverview(overview string, details []TitleDetail) string {
	block := TitleDetailOverview(details)
	if block == "" {
		return overview
	}
	if strings.TrimSpace(overview) == "" {
		return block
	}
	return strings.TrimRight(overview, "\r\n ") + "\n\n" + block
}
