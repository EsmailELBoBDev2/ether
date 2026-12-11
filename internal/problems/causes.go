package problems

import (
	"cmp"
	"context"
	"crypto/sha256"
	"fmt"
	"strings"
	"time"
)

func (s *Service) reportPlayFailure(ctx context.Context, p payload, play Occurrence) {
	if subject, typ, ok := s.playSource(ctx, p); ok {
		play.Subject, play.Type = subject, typ
		s.Report(ctx, play)
		return
	}
	code := p.str("reasonCode")
	var scope, name string
	switch code {
	case "video_conversion_off", "no_sources", "stream_limit":
	case "release_unavailable":
		profile, ok := strings.CutPrefix(p.str("reason"), "No release matched this viewer's quality profile (")
		if !ok || !strings.HasSuffix(profile, ")") {
			return
		}
		scope = strings.TrimSuffix(profile, ")")
		code = "quality_profile"
	case "required_audio_missing":
		scope = p.str("reason")
	case "pinned_release_failed", "version_unavailable", "no_matching_version", "release_identity_rejected", "unsupported_archive", "source_missing", "source_damaged":
		if play.Title == nil {
			return
		}
		scope, name = play.Title.Key, play.Title.Title
	case "provider_stream_limit", "download_service_busy", "download_limit", "download_refused", "provider_sign_in_failed", "search_paused", "indexer_budget_exhausted", "source_budget_exhausted":
		scope = p.str("indexer")
	default:
		return
	}
	digest := sha256.Sum256([]byte(scope))
	play.Subject = Subject{Kind: "cause", ID: fmt.Sprintf("%s:%x", code, digest[:12]), Name: cmp.Or(name, deviceSubject(play.Device).Name)}
	play.Facts["cause"] = code
	play.Facts["profile"] = scope
	group := key(play.Type, play.Subject.ID)
	s.mu.Lock()
	previous, found := s.playFailures[group]
	if found && previous.attemptID == play.attemptID {
		s.mu.Unlock()
		return
	}
	if len(s.playFailures) >= maxPending {
		clear(s.playFailures)
	}
	s.playFailures[group] = play
	s.mu.Unlock()
	if !found || play.At.Sub(previous.At) >= time.Hour || play.At.Before(previous.At) {
		return
	}
	s.Report(ctx, previous)
	s.Report(ctx, play)
}

func (s *Service) playSource(ctx context.Context, p payload) (Subject, string, bool) {
	var types []string
	switch p.str("reasonCode") {
	case "search_paused", "indexer_budget_exhausted", "source_budget_exhausted":
		types = []string{TypeIndexerOutage, TypeIndexerBudget}
	case "provider_sign_in_failed", "download_service_busy", "downloads_paused", "download_limit", "download_refused", "source_unavailable", "timeout":
		types = []string{TypeProviderAuth, TypeProviderOutage, TypeProviderQuota, TypeDebridFailed}
	}
	for _, typ := range types {
		rows, err := s.db.QueryContext(ctx, `SELECT subject_kind, subject_id, subject_name FROM problems WHERE type=? AND status=? ORDER BY last_seen DESC LIMIT 50`, typ, StatusOpen)
		if err != nil {
			continue
		}
		var match Subject
		for rows.Next() {
			var subject Subject
			if rows.Scan(&subject.Kind, &subject.ID, &subject.Name) != nil {
				continue
			}
			if strings.EqualFold(p.str("indexer"), subject.ID) || strings.EqualFold(p.str("indexer"), subject.Name) ||
				strings.HasPrefix(strings.ToLower(p.str("reason")), strings.ToLower(subject.Name)+" ") {
				match = subject
				break
			}
		}
		rows.Close()
		if match.ID != "" {
			return match, typ, true
		}
	}
	return Subject{}, "", false
}
