package problems

import (
	"strings"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/events"
)

func TestProviderPlanAdviceAndSettings(t *testing.T) {
	s, c := newTestService(t, Options{})
	ctx := t.Context()
	report := func(reason string) *Problem {
		t.Helper()
		s.HandleEvent(ctx, envelope(t, events.EventProviderAuthRejected, c.t, map[string]string{
			"providerId": "account+a", "providerName": "Cloud", "kind": config.DebridPremiumize, "reason": reason,
		}))
		page, err := s.List(ctx, Query{})
		if err != nil || len(page.Items) != 1 {
			t.Fatalf("list: %+v %v", page, err)
		}
		p, err := s.Get(ctx, page.Items[0].ID)
		if err != nil || len(p.Fixes) == 0 {
			t.Fatalf("problem: %+v %v", p, err)
		}
		if got := p.Fixes[0].Href; got != "/sources/debrid?providerId=account%2Ba" {
			t.Errorf("settings link: %s", got)
		}
		return p
	}
	p := report("plan")
	if !strings.Contains(p.Headline, "plan") || !strings.Contains(p.SummaryText, "Renew") || strings.Contains(p.SummaryText, "key") {
		t.Errorf("plan: %s / %s", p.Headline, p.SummaryText)
	}
	// A playback failure filed under the same account has its own reason.
	play := failed("tv", "Example", "1")
	play.ReasonCode, play.Reason = "provider_sign_in_failed", "Cloud refused the request"
	s.HandleEvent(ctx, envelope(t, events.EventPlaybackSessionFailed, c.t.Add(time.Minute), play))
	if got, err := s.Get(ctx, p.ID); err != nil || got.Affected.Plays == 0 || got.Headline != p.Headline {
		t.Errorf("lost plan advice after playback: %+v %v", got, err)
	}
	c.t = c.t.Add(48 * time.Hour)
	s.resolveQuiet(ctx)
	if s.Summary(ctx).Open == 0 {
		t.Error("silence resolved a plan refusal")
	}
	p = report("")
	if !strings.Contains(p.Headline, "sign-in") || !strings.Contains(p.SummaryText, "key") {
		t.Errorf("key: %s / %s", p.Headline, p.SummaryText)
	}
}
