package releasepolicy

import (
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

func TestOnlyKnownDatesRefuseAHomeCopy(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	day := func(n int) time.Time { return now.AddDate(0, 0, n) }
	const film, web = "Harbor.Lights.2026.1080p.WEB-DL.H.264-GRP", core.SourceWEBDL
	for name, tc := range map[string]struct {
		title  core.Title
		posted time.Time
		refuse bool
	}{
		"dates never read":            {core.Title{Released: day(-7)}, day(-2), false},
		"in cinemas, no home date":    {core.Title{Released: day(-7), HomeReleaseChecked: true, TheatricalReleaseKnown: true}, day(-2), true},
		"a month after the cinema":    {core.Title{Released: day(-31), HomeReleaseChecked: true, TheatricalReleaseKnown: true}, day(-2), false},
		"never in cinemas":            {core.Title{Released: day(-7), HomeReleaseChecked: true}, day(-2), false},
		"three days before home":      {core.Title{Released: day(-50), HomeReleaseChecked: true, TheatricalReleaseKnown: true, HomeVideoReleased: day(-1)}, day(-4), false},
		"four days before home":       {core.Title{Released: day(-50), HomeReleaseChecked: true, TheatricalReleaseKnown: true, HomeVideoReleased: day(-1)}, day(-5), true},
		"no post date, home far away": {core.Title{Released: day(-7), HomeReleaseChecked: true, TheatricalReleaseKnown: true, HomeVideoReleased: day(30)}, time.Time{}, true},
	} {
		t.Run(name, func(t *testing.T) {
			tc.title.Type = core.TypeMovie
			policy := MoviePublicationFor(&tc.title, now)
			reason := policy.Reject(core.Release{Name: film, Info: core.ReleaseInfo{Source: web}, PubDate: tc.posted})
			if (reason != "") != tc.refuse {
				t.Fatalf("refused with %q, want refused=%v", reason, tc.refuse)
			}
			if policy.DatesUnknown != (name == "dates never read") {
				t.Fatalf("dates unknown = %v", policy.DatesUnknown)
			}
		})
	}
}
