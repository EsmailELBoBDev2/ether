package playback

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

type channelUpgradeTestCatalog struct{ *fakeCatalog }

func (c channelUpgradeTestCatalog) StoredTitle(ctx context.Context, key core.RatingKey) (*core.Title, error) {
	return c.Get(ctx, key)
}

type channelUpgradeTestResolver struct {
	*fakeResolver
	candidate core.Release
}

func (r channelUpgradeTestResolver) ChannelUpgradeCandidate(context.Context, core.ResolveRequest, core.ChannelSourceUpgrade) (core.Release, bool) {
	return r.candidate, true
}

type channelUpgradeTestTranscoder struct{ *fakeTranscoder }

func (tr channelUpgradeTestTranscoder) Probe(ctx context.Context, input string) (*core.MediaInfo, error) {
	info, err := tr.fakeTranscoder.Probe(ctx, input)
	if err == nil {
		v := &info.Streams[0]
		v.Width, v.BitDepth, v.ColorTransfer = v.Height*16/9, 8, "bt709"
	}
	return info, err
}

func TestChannelUpgradeKeepsBetaOpenAndBindsProof(t *testing.T) {
	const fileSize = 64 << 20
	const runtime = 2 * time.Minute
	base, better := mkv("BASE", 8<<20, runtime), mkv("UHD", fileSize, runtime)
	better.Height, better.Codec = 2160, "hevc"
	r := core.Release{ID: better.ID, GUID: "local-file:17", Protocol: "direct",
		Name: "The.Signal.1999.2160p.WEB-DL.HEVC.mkv", Size: fileSize,
		Info: core.ReleaseInfo{Height: 2160, VideoCodec: better.Codec, Title: "The Signal", Year: 1999}}
	h := newHarness(t, []*fakeRelease{base, better}, []string{base.ID})
	h.m.deps.Catalog = channelUpgradeTestCatalog{h.catalog}
	h.m.deps.Resolver = channelUpgradeTestResolver{h.resolver, r}
	h.m.deps.Transcoder = channelUpgradeTestTranscoder{h.tr}

	file := filepath.Join(t.TempDir(), r.Name)
	f, err := os.Create(file)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write(expected(better.ID, 0, headerLen)); err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(fileSize); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	h.m.deps.OpenResolution = func(ctx context.Context, res *core.Resolution) (core.MediaSource, error) {
		src, err := h.engine.Open(ctx, res.Release.ID, []byte("nzb-"+res.Release.ID))
		if err != nil || res.Release.ID != better.ID {
			return src, err
		}
		f, err := os.Open(file)
		if err != nil {
			_ = src.Close()
			return nil, err
		}
		return &historyFileSource{MediaSource: src, file: f}, nil
	}
	h.m.SetChannelUpgradeLocalPayload(func(_ context.Context, r core.Release) ([]byte, error) {
		return []byte(fmt.Sprintf("ETHER-LOCAL/1\n{\"localRef\":%q,\"releaseId\":%q}", r.GUID, r.ID)), nil
	})
	caps := defaultCaps("fixture-channel")
	caps.BroadcastBitrateKbps = 6000
	const group = "broadcast-channel-fixture"
	ctx := t.Context()
	beta, err := h.m.PrepareChannel(ctx, owner, movieKey, caps, group)
	if err != nil || beta.SourceReleaseID() != base.ID {
		t.Fatalf("ordinary playback: %v, %v", beta, err)
	}
	defer h.m.Stop(beta.ID)
	if _, err := h.m.PrepareChannelUpgrade(ctx, owner, movieKey, caps, group, core.ChannelSourceUpgrade{MaxHeight: 2160}); err == nil {
		t.Fatal("4K opened without the advanced pipeline readiness decision")
	}

	caps.BroadcastReadyRelease = beta.SourceReleaseID()
	upgraded, err := h.m.PrepareChannelUpgrade(ctx, owner, movieKey, caps, group, core.ChannelSourceUpgrade{MaxHeight: 2160, HDR: true})
	if err != nil {
		t.Fatal(err)
	}
	defer h.m.Stop(upgraded.ID)
	if v := upgraded.Info.Video(); upgraded.SourceReleaseID() != better.ID || v == nil || v.Height != 2160 {
		t.Fatalf("trial prepared the wrong input: %v", upgraded)
	}
	if _, ok := h.m.Session(beta.ID); !ok {
		t.Fatal("preparing a better source closed the ordinary source")
	}
	if !h.m.BeginChannelUpgradeSample(upgraded.ID) {
		t.Fatal("opened trial did not begin a sample")
	}

	// Drive the counters with a controlled read window. This test checks the
	// handoff and the opened revision independently of decoder wall speed.
	trial := h.m.channelUpgradeGeneration(upgraded.ID).channelUpgrade.Load()
	at := time.Now().Add(-time.Second)
	trial.mu.Lock()
	trial.sampleStart = at.Add(-4 * time.Second)
	trial.mu.Unlock()
	trial.noteRead(1<<20, 8<<20, at.Add(-3500*time.Millisecond), at.Add(-3*time.Second))
	trial.noteRead(9<<20, 8<<20, at.Add(-time.Second), at.Add(-500*time.Millisecond))
	proof := core.ChannelDecodeProof{Format: "3840x2160@30/1 yuv420p", Route: "cpu", Media: 10 * time.Second, Speed: 2.5, At: at}
	if ok, reason := h.m.ConfirmChannelUpgrade(ctx, upgraded.ID, proof); !ok {
		t.Fatal(reason)
	}
	if !h.m.ChannelUpgradeCurrent(upgraded.ID, proof) {
		t.Fatal("fresh proof did not admit the exact 4K input")
	}
	mismatch := proof
	mismatch.Route = "videotoolbox"
	if h.m.ChannelUpgradeCurrent(upgraded.ID, mismatch) {
		t.Fatal("proof was reused for another decoder")
	}
	if err := os.Chtimes(file, at, at); err != nil {
		t.Fatal(err)
	}
	if h.m.ChannelUpgradeCurrent(upgraded.ID, proof) {
		t.Fatal("changed file revision retained its pass")
	}
}

func TestChannelUpgradeRequiresFreshSectionBytes(t *testing.T) {
	start := time.Now()
	at := start.Add(4 * time.Second)
	proof := core.ChannelDecodeProof{Format: "1920x1080@30/1 yuv420p", Route: "cpu", Media: 10 * time.Second, Speed: 2.5, At: at}
	trial := &channelUpgrade{}
	trial.noteRead(0, 16<<20, start.Add(-time.Second), start)
	trial.sampleStart = start
	trial.noteRead(0, 16<<20, start, start.Add(3*time.Second))
	if trial.bytes != 0 || trial.sampleRejection(40<<20, time.Minute, at, proof) == "" {
		t.Fatal("re-reading warm-up bytes produced a pass")
	}
	trial.noteRead(8<<20, 16<<20, start, start.Add(time.Second))
	trial.noteRead(16<<20, 16<<20, start.Add(2*time.Second), start.Add(3*time.Second))
	if trial.bytes != 16<<20 {
		t.Fatalf("overlapping reads counted %d bytes", trial.bytes)
	}
	if got := trial.sampleRejection(40<<20, time.Minute, at, proof); got != "" {
		t.Fatal(got)
	}
	if got := trial.sampleRejection(40<<20, time.Minute, at.Add(2*time.Minute), proof); got == "" {
		t.Fatal("expired proof passed")
	}
}
