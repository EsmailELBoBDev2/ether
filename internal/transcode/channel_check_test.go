package transcode

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/hoststat"
)

// Playing or opening a channel only ever reads the stored check.
func TestNothingThatPlaysStartsAChannelCheck(t *testing.T) {
	e := newRealEnv(t, WithoutHWDetection())
	f := RawFormat{Width: 320, Height: 180, FPSNum: 30, FPSDen: 1, SampleRate: 48000, Channels: 2, PixelFormat: "yuv420p"}
	clip := filepath.Join(e.dir, "clip.mkv")
	e.gen(t, "clip.mkv", 2, "-c:v", "libx264", "-preset", "ultrafast", "-c:a", "aac")
	if _, ok := e.m.ChannelCapability(); ok {
		t.Fatal("a result without a check")
	}
	dec, err := e.m.StartDecoder(t.Context(), DecoderRequest{InputURL: clip, Format: f})
	if err != nil {
		t.Fatal(err)
	}
	enc, err := e.m.StartEncoder(t.Context(), EncoderRequest{Source: f, SegmentDuration: time.Second, Decision: core.Decision{VideoCodec: "h264", AudioCodec: "aac", MaxHeight: 180, BitrateKbps: 500}})
	if err != nil {
		t.Fatal(err)
	}
	frame, err := dec.Next(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := enc.Write(t.Context(), frame); err != nil {
		t.Fatal(err)
	}
	if g, err := e.m.ReserveChannelWork(optional1080); err == nil {
		g.Release()
	}
	enc.Close()
	dec.Close()
	if _, ok := e.m.ChannelCapability(); ok || e.m.channelCheck.runs.Load() != 0 {
		t.Fatalf("playing started a check: %d runs", e.m.channelCheck.runs.Load())
	}
}

// fakeIdentity stands in for the verified hardware.
func fakeIdentity(m *Manager, first channelIdentity) func(channelIdentity) {
	var now atomic.Pointer[channelIdentity]
	now.Store(&first)
	m.channelCheck.identity = func() channelIdentity { return *now.Load() }
	return func(id channelIdentity) { now.Store(&id) }
}

func storedCheck(speed float64, checked string) ChannelCapability {
	return ChannelCapability{Cores: hoststat.CPUAllowance().Cores, Checked: checked, Tiers: []ChannelTier{{Codec: "h264", Height: 1080, Speed: speed, Cores: 0.5}}}
}

func TestStoredChannelCheckFollowsTheHardware(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cache", "channel-capability.json")
	if err := WriteCapabilityCache(path, channelCheckFormat, fmt.Sprintf("card A/channel-%d", channelCheckVersion), storedCheck(2.5, "A release 1")); err != nil {
		t.Fatal(err)
	}
	e := newRealEnv(t, WithoutHWDetection())
	e.m.opts.cpuLoad = func() float64 { return 100 } // never quiet enough to measure
	set := fakeIdentity(e.m, channelIdentity{})
	usable := func() bool { _, ok := e.m.ChannelCapability(); return ok }
	e.m.StartChannelCheck(t.Context(), path)
	time.Sleep(50 * time.Millisecond)
	if usable() || e.m.channelCost() != unmeasuredCost {
		t.Fatal("used a stored speed before the hardware was verified")
	}
	set(channelIdentity{hardware: "card A", check: "A release 1"})
	waitFor(t, "the stored check", usable)
	if cost := e.m.channelCost(); cost != 0.25 { // half a core against the model's 2
		t.Fatalf("cost = %v, want 0.25", cost)
	}
	// Each change applies to the very next channel start, before any new check.
	for name, id := range map[string]channelIdentity{"switched off or failed": {}, "another card or driver": {hardware: "card B", check: "B release 1"}} {
		set(id)
		if usable() || e.m.channelCost() != unmeasuredCost {
			t.Fatalf("%s: still used the old speed", name)
		}
		set(channelIdentity{hardware: "card A", check: "A release 1"})
		waitFor(t, "the stored check again", usable)
	}
	set(channelIdentity{hardware: "card A", check: "A release 2"}) // Ether was updated
	if !usable() {
		t.Fatal("an Ether update dropped a speed that still holds")
	}
	if n := e.m.channelCheck.runs.Load(); n != 0 {
		t.Fatalf("measured %d times on a busy server", n)
	}
}

// A check that was running while the hardware changed must not be published.
func TestChannelCheckIsDroppedWhenHardwareChanges(t *testing.T) {
	m, _, _ := ledgerManager(8)
	m.opts.cpuLoad = func() float64 { return 100 }
	changed := false
	if _, err := m.measureChannels(t.Context(), func() bool { defer func() { changed = true }(); return !changed }); !errors.Is(err, errChannelHardwareChanged) {
		t.Fatalf("err = %v, want the hardware change", err)
	}
}

func TestChannelVerdictDoubtsImplausibleResults(t *testing.T) {
	at := func(backend string, cores, speed float64) ChannelCapability {
		return ChannelCapability{Cores: cores, Tiers: []ChannelTier{{Codec: "h264", Height: 1080, Backend: backend, Speed: speed, Cores: 1}}}
	}
	for _, tc := range []struct {
		name string
		c    ChannelCapability
		want ChannelVerdict
	}{
		{"nothing measured", ChannelCapability{Cores: 8}, ChannelInDoubt},
		{"fast processor", at(AccelNone, 6, 9.1), ChannelFast},
		{"fast processor, 40 times too low", at(AccelNone, 6, 9.1/40), ChannelInDoubt},
		{"old two-core processor", at(AccelNone, 2, 0.6), ChannelSlow},
		{"graphics card below real time", at(AccelNVENC, 6, 0.4), ChannelInDoubt},
		{"graphics card with little margin", at(AccelQSV, 4, 1.2), ChannelSlow},
	} {
		if got, _ := tc.c.Judge("h264", 1080); got != tc.want {
			t.Errorf("%s: verdict %d, want %d", tc.name, got, tc.want)
		}
	}
}

func TestBusyServerIsNotMeasured(t *testing.T) {
	m, _, _ := ledgerManager(8)
	m.opts.cpuLoad = func() float64 { return 100 }
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if _, err := m.measureChannels(ctx, func() bool { return true }); err == nil || m.channelCheck.runs.Load() != 0 {
		t.Fatalf("measured a busy server: %d runs, err %v", m.channelCheck.runs.Load(), err)
	}
}

func TestImplausiblyCheapChannelKeepsTheModel(t *testing.T) {
	// What a Windows server reported while decoding on its processor.
	cheap := ChannelCapability{Cores: 4, Tiers: []ChannelTier{{Codec: "h264", Height: 1080, Backend: AccelQSV, Speed: 1.71, Cores: 0.03}}}
	if got := cheap.cost(); got != unmeasuredCost {
		t.Fatalf("cost = %v, want the unmeasured %v", got, unmeasuredCost)
	}
	believable := ChannelCapability{Cores: 18, Tiers: []ChannelTier{{Codec: "h264", Height: 1080, Backend: AccelVideoToolbox, Speed: 9.2, Cores: 0.13}}}
	if got := believable.cost(); got >= unmeasuredCost {
		t.Fatalf("a believable measurement was ignored: %v", got)
	}
}
