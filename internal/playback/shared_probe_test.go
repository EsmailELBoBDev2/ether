package playback

import (
	"context"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/logredact"
)

func TestSharedReleaseProbeSkipsNativeProbeForAnotherViewer(t *testing.T) {
	var native atomic.Int32
	h := newHarness(t, []*fakeRelease{mkv("rel", 10000, time.Minute)}, []string{"rel"}, withNativeProbe(
		func(_ context.Context, src core.MediaSource) (*core.MediaInfo, error) {
			native.Add(1)
			return nativeInfo(src), nil
		}, nil))
	logs := &logRecorder{}
	h.m.log = slog.New(logs)
	first := h.prepare(owner, movieKey, "owner-client")
	if native.Load() != 1 {
		t.Fatalf("first viewer's native probes = %d", native.Load())
	}
	second := h.prepare(friend, movieKey, "friend-client")
	if native.Load() != 1 {
		t.Fatalf("second viewer probed again (%d native probes) although the release's facts were cached", native.Load())
	}
	if h.tr.probes != 0 {
		t.Fatalf("ffprobe ran %d times", h.tr.probes)
	}
	if second.Resolution.Release.ID != first.Resolution.Release.ID {
		t.Fatalf("second viewer played %s, first %s", second.Resolution.Release.ID, first.Resolution.Release.ID)
	}
	a, b := first.Info, second.Info
	if b.Estimated || a.Duration != b.Duration || a.Container != b.Container || len(a.Streams) != len(b.Streams) ||
		b.Video() == nil || a.Video().Codec != b.Video().Codec || a.Video().Height != b.Video().Height {
		t.Fatalf("cached facts differ from the probe: %+v vs %+v", a, b)
	}
	ref := logredact.Fingerprint("rel")
	if !logs.has(slog.LevelInfo, "playback probe", map[string]string{"release_ref": ref, "source": "native"}) {
		t.Fatal("native probe not logged")
	}
	if !logs.has(slog.LevelInfo, "playback probe", map[string]string{"release_ref": ref, "source": "cross-user cache"}) {
		t.Fatal("cross-user cache probe not logged")
	}
}

func TestSharedReleaseProbeIgnoredForAnotherFileSize(t *testing.T) {
	var native atomic.Int32
	h := newHarness(t, []*fakeRelease{mkv("rel", 10000, time.Minute)}, []string{"rel"}, withNativeProbe(
		func(_ context.Context, src core.MediaSource) (*core.MediaInfo, error) {
			native.Add(1)
			return nativeInfo(src), nil
		}, nil))
	stale := core.MediaInfo{Container: "mkv", Duration: time.Minute, Size: 9999, Streams: []core.StreamInfo{
		{Index: 0, Type: "video", Codec: "h264", Width: 1280, Height: 720},
		{Index: 1, Type: "audio", Codec: "aac", Channels: 2},
	}}
	if _, _, ok := h.m.noteReleaseProbeMemory(core.Release{ID: "rel"}, []byte("nzb-rel"), stale); !ok {
		t.Fatal("could not seed the shared probe cache")
	}
	ps := h.prepare(owner, movieKey, "size-mismatch")
	if native.Load() != 1 {
		t.Fatalf("native probes = %d; facts of another file size were used", native.Load())
	}
	if v := ps.Info.Video(); v == nil || v.Codec != "hevc" {
		t.Fatalf("session info = %+v", ps.Info)
	}
}
