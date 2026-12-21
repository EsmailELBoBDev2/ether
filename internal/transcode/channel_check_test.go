package transcode

import (
	"context"
	"os"
	"path/filepath"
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
	if _, ok := e.m.ChannelCapability(); ok || e.m.channelCheck.runs.Load() != 0 || len(e.m.channelCheck.wake) != 0 {
		t.Fatalf("playing started or queued a check: %d runs, %d queued", e.m.channelCheck.runs.Load(), len(e.m.channelCheck.wake))
	}
}

func TestChannelCheckIsStoredAndReused(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cache", "channel-capability.json")
	e := newRealEnv(t, WithoutHWDetection())
	await := func(m *Manager) ChannelCapability {
		t.Helper()
		var got ChannelCapability
		waitFor(t, "channel check", func() bool { var ok bool; got, ok = m.ChannelCapability(); return ok })
		return got
	}
	stored := ChannelCapability{Cores: hoststat.CPUAllowance().Cores, Tiers: []ChannelTier{{Codec: "h264", Height: 1080, Backend: AccelNone, Speed: 2.5, Cores: 0.5}}}
	file := e.m.channelCheckIdentity()
	file.Result = stored
	if err := writeChannelCheck(path, file); err != nil {
		t.Fatal(err)
	}
	e.m.StartChannelCheck(t.Context(), path)
	got := await(e.m)
	if tier, ok := got.Tier("h264", 1080); !ok || tier.Speed != 2.5 || e.m.channelCheck.runs.Load() != 0 {
		t.Fatalf("restart measured again: %+v after %d runs", got, e.m.channelCheck.runs.Load())
	}
	// Half a core measured against the model's 2 quarters every modelled cost.
	e.m.channels.mu.Lock()
	factor := e.m.channels.factor
	e.m.channels.mu.Unlock()
	if factor != 0.25 {
		t.Fatalf("measured cost factor = %v, want 0.25", factor)
	}
	stored.Cores *= 2
	e.m.channelCheck.result.Store(&stored)
	if _, ok := e.m.ChannelCapability(); ok {
		t.Fatal("used a check made with twice the processor time")
	}
}

func TestDamagedChannelCheckIsIgnored(t *testing.T) {
	path := filepath.Join(t.TempDir(), "check.json")
	for _, body := range []string{"", "{", `{"result":{"tiers":[]}}`} {
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if f, ok := readChannelCheck(path); ok {
			t.Fatalf("accepted %q as %+v", body, f)
		}
	}
}

// Opt-in: ETHER_CHANNEL_CHECK=1 measures this machine as a new install would.
func TestMeasureChannelsHere(t *testing.T) {
	if os.Getenv("ETHER_CHANNEL_CHECK") == "" {
		t.Skip("opt-in measurement")
	}
	var opts []Option
	if os.Getenv("ETHER_CHANNEL_CHECK") == "cpu" {
		opts = append(opts, WithoutHWDetection())
	}
	e := newRealEnv(t, opts...)
	began := time.Now()
	result, err := e.m.measureChannelsOnce(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, tier := range result.Tiers {
		t.Logf("%dp %s on %q: %.2fx real time, %.2f cores (allowance %.1f)", tier.Height, tier.Codec, tier.Backend, tier.Speed, tier.Cores, result.Cores)
	}
	t.Logf("check took %s", time.Since(began).Round(100*time.Millisecond))
}

func TestChannelVerdictDoubtsImplausibleResults(t *testing.T) {
	at := func(backend string, cores, speed float64, trouble int) ChannelCapability {
		return ChannelCapability{Cores: cores, Tiers: []ChannelTier{{Codec: "h264", Height: 1080, Backend: backend, Speed: speed, Cores: 1, Trouble: trouble}}}
	}
	for _, tc := range []struct {
		name string
		c    ChannelCapability
		want ChannelVerdict
	}{
		{"nothing measured", ChannelCapability{Cores: 8}, ChannelInDoubt},
		{"fast processor", at(AccelNone, 6, 9.1, 0), ChannelFast},
		{"fast processor, 40 times too low", at(AccelNone, 6, 9.1/40, 0), ChannelInDoubt},
		{"old two-core processor", at(AccelNone, 2, 0.6, 0), ChannelSlow},
		{"graphics card below real time", at(AccelNVENC, 6, 0.4, 0), ChannelInDoubt},
		{"graphics card with little margin", at(AccelQSV, 4, 1.2, 0), ChannelSlow},
		{"slow processor, 40 times too high, then real use", at(AccelNone, 2, 24.0/40*2, 1), ChannelSlow},
		{"fast enough despite one bad evening", at(AccelNone, 6, 9.1, 1), ChannelFast},
	} {
		if got, _ := tc.c.Judge("h264", 1080); got != tc.want {
			t.Errorf("%s: verdict %d, want %d", tc.name, got, tc.want)
		}
	}
}

func TestRealUseCorrectsTheStoredCheck(t *testing.T) {
	path := filepath.Join(t.TempDir(), "check.json")
	m, _, _ := ledgerManager(4)
	m.channelCheck.keep(path, channelCheckFile{Result: ChannelCapability{Cores: hoststat.CPUAllowance().Cores, Tiers: []ChannelTier{{Codec: "h264", Height: 1080, Speed: 2, Cores: 1}}}})
	verdict := func() ChannelVerdict {
		f, ok := readChannelCheck(path)
		if !ok {
			t.Fatal("correction was not stored")
		}
		v, _ := f.Result.Judge("h264", 1080)
		return v
	}
	m.NoteChannel("h264", 1080, false)
	if verdict() != ChannelSlow {
		t.Fatal("a channel that could not keep up changed nothing")
	}
	m.NoteChannel("h264", 1080, true)
	if verdict() != ChannelFast {
		t.Fatal("a channel that kept up did not restore the picture")
	}
	if m.channelCheck.runs.Load() != 0 {
		t.Fatal("real use started a check")
	}
}

func TestBusyServerIsNotMeasured(t *testing.T) {
	m, _, _ := ledgerManager(8)
	m.opts.cpuLoad = func() float64 { return 100 }
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if _, err := m.measureChannels(ctx); err == nil || m.channelCheck.runs.Load() != 0 {
		t.Fatalf("measured a busy server: %d runs, err %v", m.channelCheck.runs.Load(), err)
	}
}
