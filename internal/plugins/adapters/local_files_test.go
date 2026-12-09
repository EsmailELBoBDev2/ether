package adapters_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/plugins/adapters"
)

// A native local-file release rides the same direct-file playback path as
// Arr files: offered by LocalFileReleases, prepared into an ETHER-LOCAL
// payload, and opened by the engine through the local open hook.
func TestNativeLocalFilePlaybackPath(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "movie.mkv")
	if err := os.WriteFile(file, []byte("0123456789"), 0o600); err != nil {
		t.Fatal(err)
	}
	rel := core.Release{
		ID: "local:abc", GUID: "local-file:42", Name: "movie.mkv",
		Protocol: "direct", Size: 10, Indexer: "Local files",
	}
	sources := adapters.NewStreamSources(nil)
	sources.SetLocalFiles(
		func(context.Context, core.SearchRequest) []core.Release { return []core.Release{rel} },
		func(_ context.Context, r core.Release) ([]byte, error) {
			return (adapters.LocalPayload{LocalRef: r.GUID, ReleaseID: r.ID}).Encode(), nil
		},
		func(_ context.Context, ref string) (*os.File, error) {
			if ref != "local-file:42" {
				return nil, core.ErrNotAvailable
			}
			return os.Open(file)
		},
	)

	ctx := context.Background()
	rels, _ := sources.LocalFileReleases(ctx, core.SearchRequest{Type: core.TypeMovie})
	found := false
	for _, r := range rels {
		if r.GUID == "local-file:42" && r.GrantedLocalFile() {
			found = true
		}
	}
	if !found {
		t.Fatalf("native release not offered: %v", rels)
	}
	payload, err := sources.FetchNZB(ctx, rel)
	if err != nil || !adapters.IsLocalPayload(payload) {
		t.Fatalf("prepare: %v", err)
	}
	engine := sources.WrapEngine(nil)
	ok, err := engine.CheckRelease(ctx, rel.ID, payload)
	if err != nil || !ok {
		t.Fatalf("check: ok=%v err=%v", ok, err)
	}
	src, err := engine.Open(ctx, rel.ID, payload)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer func() { _ = src.Close() }()
	buf := make([]byte, 4)
	n, err := src.ReadAt(buf, 2)
	if err != nil || n != 4 || string(buf) != "2345" {
		t.Fatalf("read: n=%d buf=%q err=%v", n, buf, err)
	}
}
