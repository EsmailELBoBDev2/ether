package problems

import (
	"archive/zip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"github.com/braedonsaunders/ether/internal/llm"
)

// ErrNoModel means no language model is configured.
var ErrNoModel = errors.New("no language model is configured")

const explainSystem = `You help the owner of Ether, a home media server, understand a problem it noticed. The owner is not technical. Explain in plain, friendly words, in at most three short paragraphs: what most likely went wrong, why, and exactly what to try, in order. Refer to console pages by the names given. Do not invent settings. Do not use markdown headings or tables.`

// Explain asks the configured language model to explain one problem. The
// prompt holds no credentials, keys, links, tokens or network addresses.
// It is only ever called by the owner pressing "Explain this".
func (s *Service) Explain(ctx context.Context, id string) (string, error) {
	var model LLM
	if s.opts.LLM != nil {
		model = s.opts.LLM()
	}
	if model == nil || !model.Enabled() {
		return "", ErrNoModel
	}
	p, err := s.Get(ctx, id)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, s.opts.ExplainLimit)
	defer cancel()
	out, err := model.Chat(ctx, []llm.Message{{Role: "system", Content: explainSystem}, {Role: "user", Content: explainPrompt(p)}}, false)
	if err != nil {
		return "", err
	}
	return clip(strings.TrimSpace(out), 4000), nil
}

// explainPrompt describes the problem with every value scrubbed. Indexer
// names are replaced, so a private indexer is never named to a model.
func explainPrompt(p *Problem) string {
	hide := func(s string) string { return s }
	if p.Subject.Kind == "indexer" && p.Subject.Name != "" {
		name := p.Subject.Name
		hide = func(s string) string { return strings.ReplaceAll(s, name, "the indexer") }
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Problem: %s\n", Scrub(hide(p.Headline)))
	fmt.Fprintf(&b, "Kind: %s (severity %s, status %s)\n", p.Type, p.Severity, p.Status)
	fmt.Fprintf(&b, "Happened %d times between %s and %s.\n", p.Occurrences, p.FirstSeen.Format(time.RFC3339), p.LastSeen.Format(time.RFC3339))
	fmt.Fprintf(&b, "Affected: %d viewers, %d devices, %d Plays.\n", p.Affected.Viewers, p.Affected.Devices, p.Affected.Plays)
	fmt.Fprintf(&b, "What Ether says: %s\n", Scrub(hide(p.SummaryText)))
	if len(p.AlreadyDone) > 0 {
		done := make([]string, 0, len(p.AlreadyDone))
		for _, l := range p.AlreadyDone {
			done = append(done, l.Label)
		}
		fmt.Fprintf(&b, "Ether already: %s.\n", strings.Join(done, "; "))
	}
	if len(p.Fixes) > 0 {
		labels := make([]string, 0, len(p.Fixes))
		for _, f := range p.Fixes {
			labels = append(labels, f.Label)
		}
		fmt.Fprintf(&b, "Suggested next steps in the console: %s.\n", strings.Join(labels, "; "))
	}
	b.WriteString("\nTimeline (most recent last):\n")
	steps := p.Timeline
	if len(steps) > 25 {
		steps = steps[len(steps)-25:]
	}
	lines := 0
	for _, e := range steps {
		fmt.Fprintf(&b, "- %s %s: %s", e.At.Format(time.RFC3339), e.Kind, Scrub(hide(e.Text)))
		if len(e.Detail) > 0 {
			b.WriteString(" [" + Scrub(hide(formatDetail(exportDetail(e.Detail)))) + "]")
		}
		b.WriteByte('\n')
		for _, l := range e.Logs {
			if lines >= 60 {
				break
			}
			l = exportLine(l)
			fmt.Fprintf(&b, "    log %s %s %s\n", l.Level, hide(l.Msg), hide(formatDetail(l.Attrs)))
			lines++
		}
	}
	return clip(b.String(), 16000)
}

func formatDetail(d map[string]string) string {
	keys := make([]string, 0, len(d))
	for k := range d {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, k+"="+d[k])
	}
	return strings.Join(parts, " ")
}

// WriteBundle writes a scrubbed zip for support: the problem as JSON and a
// readable timeline with its log lines.
func (s *Service) WriteBundle(ctx context.Context, id string, w io.Writer) error {
	p, err := s.Get(ctx, id)
	if err != nil {
		return err
	}
	exported := *p
	exported.Headline = Scrub(p.Headline)
	exported.SummaryText = Scrub(p.SummaryText)
	exported.Timeline = make([]TimelineEntry, len(p.Timeline))
	for i, e := range p.Timeline {
		e.Text = Scrub(e.Text)
		if len(e.Detail) > 0 {
			e.Detail = exportDetail(e.Detail)
		}
		logs := make([]LogLine, len(e.Logs))
		for j, l := range e.Logs {
			logs[j] = exportLine(l)
		}
		e.Logs = logs
		exported.Timeline[i] = e
	}
	// Viewer names stay out of a file meant for someone else.
	exported.AffectedDetail = AffectedDetail{Viewers: []Ref{}, Devices: exported.AffectedDetail.Devices, Titles: exported.AffectedDetail.Titles}
	z := zip.NewWriter(w)
	f, err := z.Create("problem.json")
	if err != nil {
		return err
	}
	enc := json.NewEncoder(f)
	enc.SetIndent("", "  ")
	if err := enc.Encode(exported); err != nil {
		return err
	}
	f, err = z.Create("timeline.txt")
	if err != nil {
		return err
	}
	fmt.Fprintf(f, "%s\n%s\n\n", exported.Headline, exported.SummaryText)
	for _, e := range exported.Timeline {
		fmt.Fprintf(f, "%s  %-10s %s\n", e.At.Format(time.RFC3339), e.Kind, e.Text)
		if len(e.Detail) > 0 {
			fmt.Fprintf(f, "    %s\n", formatDetail(e.Detail))
		}
		for _, l := range e.Logs {
			fmt.Fprintf(f, "    %s %-5s %s %s\n", l.At.Format("15:04:05.000"), l.Level, l.Msg, formatDetail(l.Attrs))
		}
	}
	return z.Close()
}
