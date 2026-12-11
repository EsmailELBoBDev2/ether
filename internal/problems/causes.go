package problems

import (
	"cmp"
	"context"
	"fmt"
	"strings"
	"time"
)

// A failed Play whose reason names a source (an indexer that is paused or
// out of searches, a provider that rejected the sign-in or asked Ether to
// slow down, versions that were all rejected) is also filed under that
// source's problem, so the source problem lists the viewers it turned
// away. The Play keeps its own problem on the device too.

type playCause struct {
	typ string
	// existing files the Play only under a source problem that is already
	// open (the source's own event opens it); otherwise the Play opens it.
	existing bool
}

var playCauses = map[string]playCause{
	"search_paused":             {typ: TypeIndexerOutage, existing: true},
	"indexer_budget_exhausted":  {typ: TypeIndexerBudget, existing: true},
	"source_budget_exhausted":   {typ: TypeIndexerBudget, existing: true},
	"provider_sign_in_failed":   {typ: TypeProviderAuth, existing: true},
	"download_service_busy":     {typ: TypeProviderThrottled},
	"no_matching_version":       {typ: TypeReleasesRejected},
	"release_identity_rejected": {typ: TypeReleasesRejected},
}

// maxCauseCandidates bounds the open source problems read per failed Play.
const maxCauseCandidates = 20

// fileUnderCause adds a failed Play to the source problem its reason names.
func (s *Service) fileUnderCause(ctx context.Context, p payload, play Occurrence, at time.Time) {
	cause, ok := playCauses[p.str("reasonCode")]
	if !ok {
		return
	}
	reason := p.str("reason")
	var subjects []Subject
	switch {
	case cause.existing:
		subjects = s.openSubjects(ctx, cause.typ, reason, p.str("indexer"))
	case cause.typ == TypeProviderThrottled:
		name := strings.TrimSpace(strings.TrimSuffix(reason, " asked Ether to slow down"))
		if name == reason || name == "" {
			name = "Download service"
		}
		subjects = []Subject{{Kind: "provider", ID: "throttled:" + strings.ToLower(name), Name: name}}
	case cause.typ == TypeReleasesRejected:
		if play.Title == nil {
			return
		}
		subjects = []Subject{{Kind: "title", ID: play.Title.Key, Name: play.Title.Title}}
	}
	who := "A viewer"
	if play.Viewer != nil && play.Viewer.Name != "" {
		who = play.Viewer.Name
	}
	device := "a device"
	if play.Device != nil && play.Device.Name != "" {
		device = play.Device.Name
	}
	for _, subject := range subjects {
		// A Play retried several times counts once under its cause too.
		attempt := ""
		if play.attemptID != "" {
			attempt = play.attemptID + "\x00" + cause.typ + "\x00" + subject.ID
		}
		s.Report(ctx, Occurrence{
			attemptID: attempt,
			Type:      cause.typ, Subject: subject, At: at, Viewer: play.Viewer, Device: play.Device, Title: play.Title, Play: true,
			Text:      fmt.Sprintf("%s couldn't play %s on %s: %s", who, titleName(play.Title), device, cmp.Or(reason, "the source turned it away")),
			Detail:    play.Detail,
			Correlate: play.Correlate,
		})
	}
}

// openSubjects picks the open problems of typ a failed Play belongs to:
// those whose subject the reason (or the Play's indexer) names, or else the
// most recent one. It reads only open problems of one type.
func (s *Service) openSubjects(ctx context.Context, typ, reason, indexer string) []Subject {
	rows, err := s.db.QueryContext(ctx, `SELECT subject_kind, subject_id, subject_name FROM problems WHERE type=? AND status=? ORDER BY last_seen DESC LIMIT ?`, typ, StatusOpen, maxCauseCandidates)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var all, named []Subject
	lowerReason := strings.ToLower(reason)
	for rows.Next() {
		var sub Subject
		if rows.Scan(&sub.Kind, &sub.ID, &sub.Name) != nil {
			continue
		}
		all = append(all, sub)
		name := strings.ToLower(strings.TrimSpace(sub.Name))
		if name != "" && (strings.Contains(lowerReason, name) || strings.EqualFold(indexer, sub.Name) || strings.EqualFold(indexer, sub.ID)) {
			named = append(named, sub)
		}
	}
	if len(named) > 0 {
		return named
	}
	if len(all) > 0 {
		return all[:1]
	}
	return nil
}
