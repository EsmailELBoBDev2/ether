package resolver

import (
	"context"
	"slices"
	"testing"

	"github.com/braedonsaunders/ether/internal/core"
)

type nativeLocalTestIndexer struct {
	localLib core.LibraryID
	localRel core.Release
	remote   core.Release
}

func (i *nativeLocalTestIndexer) Name() string { return "native-local-test" }

func (i *nativeLocalTestIndexer) allowed(ctx context.Context) bool {
	allowed, restricted := core.CatalogViewerAllowedLibraries(ctx)
	return !restricted || slices.Contains(allowed, i.localLib)
}

func (i *nativeLocalTestIndexer) MayHaveLocalFile(ctx context.Context, _ core.SearchRequest) bool {
	return i.allowed(ctx)
}

func (i *nativeLocalTestIndexer) NativeLocalFileReleases(ctx context.Context, _ core.SearchRequest) []core.Release {
	if !i.allowed(ctx) {
		return nil
	}
	return []core.Release{i.localRel}
}

func (i *nativeLocalTestIndexer) Search(_ context.Context, _ core.SearchRequest) ([]core.Release, error) {
	return []core.Release{i.remote}, nil
}

func (i *nativeLocalTestIndexer) FetchNZB(_ context.Context, r core.Release) ([]byte, error) {
	return []byte("payload:" + r.ID), nil
}

func TestNativeLocalPreferAndViewerLibraryScope(t *testing.T) {
	localRel := withParsed(rel("local:deadbeef", "The.Signal.1999.1080p.WEB-DL.AAC2.0.H264-GRP.mkv", 4000))
	localRel.Protocol = "direct"
	localRel.GUID = "local-file:42"
	localRel.Indexer = "Local files"
	localRel.TitleIDs = matrixTitle().IDs
	localRel.TitleIDsEchoed = true

	remoteRel := withParsed(rel("remote:1", "The.Signal.1999.1080p.WEB-DL.AAC2.0.H264-GRP", 4500))
	remoteRel.TitleIDs = matrixTitle().IDs
	remoteRel.TitleIDsEchoed = true

	idx := &nativeLocalTestIndexer{
		localLib: 7,
		localRel: localRel,
		remote:   remoteRel,
	}
	cfg := testCfg()
	s := New(idx, fakeHealth{}, nil, cfg, Options{})
	t.Cleanup(func() { _ = s.Close() })

	owner := &core.User{ID: 1, IsOwner: true}
	restricted := &core.User{ID: 2, AllowedLibraries: []core.LibraryID{1}}
	ctx := core.WithIndexerPurpose(t.Context(), core.IndexerPurposePlayback)

	// MayHaveLocalFile propagates req.User library permissions.
	if !s.MayHaveLocalFile(ctx, core.ResolveRequest{Title: matrixTitle(), User: owner}) {
		t.Fatal("owner MayHaveLocalFile = false, want true")
	}
	if s.MayHaveLocalFile(ctx, core.ResolveRequest{Title: matrixTitle(), User: restricted}) {
		t.Fatal("restricted viewer MayHaveLocalFile = true for disallowed library 7")
	}

	// Explicit Prefer: "local:..." with PreferredOnly: true must query native local files.
	res, err := s.Resolve(ctx, core.ResolveRequest{
		Title:         matrixTitle(),
		Client:        webCaps(),
		User:          owner,
		Prefer:        localRel.ID,
		PreferredOnly: true,
	})
	if err != nil {
		t.Fatalf("Resolve(Prefer=local:..., PreferredOnly=true): %v", err)
	}
	if res.Release.ID != localRel.ID {
		t.Fatalf("Resolve(Prefer=local:...) picked %q, want %q", res.Release.ID, localRel.ID)
	}

	// Owner's Auto resolution picks the native local file (and caches releases).
	autoOwner, err := s.Resolve(ctx, core.ResolveRequest{
		Title:  matrixTitle(),
		Client: webCaps(),
		User:   owner,
	})
	if err != nil || autoOwner.Release.ID != localRel.ID {
		t.Fatalf("owner Auto Resolve = %+v, err=%v; want %q", autoOwner, err, localRel.ID)
	}

	// Restricted viewer must NOT inherit the owner's cached local-file: release.
	autoRestricted, err := s.Resolve(ctx, core.ResolveRequest{
		Title:  matrixTitle(),
		Client: webCaps(),
		User:   restricted,
	})
	if err != nil {
		t.Fatalf("restricted viewer Auto Resolve: %v", err)
	}
	if autoRestricted.Release.ID != remoteRel.ID {
		t.Fatalf("restricted viewer got %q (leaked disallowed local file), want %q", autoRestricted.Release.ID, remoteRel.ID)
	}
}
