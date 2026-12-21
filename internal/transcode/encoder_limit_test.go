package transcode

import (
	"testing"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/hoststat"
)

func TestAutomaticEncoderLimit(t *testing.T) {
	check := func(backend string, allowance, speed, cores float64, sessions int) *ChannelCapability {
		return &ChannelCapability{Cores: allowance, Sessions: sessions, Tiers: []ChannelTier{{Codec: "h264", Height: 1080, Backend: backend, Speed: speed, Cores: cores}}}
	}
	const gb = int64(1) << 30
	for _, tc := range []struct {
		name     string
		c        *ChannelCapability
		cores    float64
		memory   int64
		want     int
		measured bool
	}{
		{"not checked yet", nil, 16, 64 * gb, 2, false},
		{"M5 Max graphics", check(AccelVideoToolbox, 18, 9.2, 0.13, 0), 18, 64 * gb, 6, true},
		{"M5 Max processor", check(AccelNone, 18, 13.5, 0.47, 0), 18, 64 * gb, 9, true},
		{"older Quick Sync", check(AccelQSV, 4, 1.7, 0.03, 0), 4, 16 * gb, 2, true},
		{"fast card, driver allows 3", check(AccelNVENC, 12, 20, 0.2, 3), 12, 32 * gb, 3, true},
		{"fast card, no driver limit found", check(AccelNVENC, 12, 40, 0.2, 16), 12, 64 * gb, 16, true},
		{"little memory", check(AccelVideoToolbox, 8, 9.2, 0.13, 0), 8, 2 * gb, 2, true},
		{"few cores beside a fast card", check(AccelNVENC, 2, 20, 0.4, 8), 2, 16 * gb, 3, true},
		{"implausible result", check(AccelNVENC, 12, 0.3, 0.2, 8), 12, 32 * gb, 2, false},
		{"container shrank since the check", check(AccelNone, 18, 13.5, 0.47, 0), 4, 64 * gb, 2, false},
	} {
		m, _, _ := ledgerManager(tc.cores)
		m.channelCheck.result.Store(tc.c)
		if got, measured := m.automaticEncoderLimit(hoststat.CPULimit{Cores: tc.cores, Complete: true}, tc.memory); got != tc.want || measured != tc.measured {
			t.Errorf("%s: %d (measured=%v), want %d (measured=%v)", tc.name, got, measured, tc.want, tc.measured)
		}
	}
	m, _, _ := ledgerManager(8)
	for chosen, want := range map[int]int{0: 0, 1: 1, 2: 2, 12: 12} {
		m.cfg.MaxTranscodes = chosen
		if got := m.VideoEncoderLimit(); got != want {
			t.Errorf("owner chose %d: limit %d", chosen, got)
		}
		if got := m.EncoderLimitStatus(); got != (EncoderLimitStatus{Effective: want}) {
			t.Errorf("owner chose %d: status %+v", chosen, got)
		}
	}
	m.cfg.MaxTranscodes = config.AutomaticTranscodes
	if got := m.EncoderLimitStatus(); got != (EncoderLimitStatus{Effective: 2, Automatic: true}) {
		t.Errorf("automatic fallback status = %+v", got)
	}
}
