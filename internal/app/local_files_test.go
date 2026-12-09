package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/localmedia"
	"github.com/braedonsaunders/ether/internal/plugins/adapters"
	"github.com/braedonsaunders/ether/internal/store"
)

func TestPrepareLocalFileRejectsForgedReleaseAndChecksViewer(t *testing.T) {
	db := store.OpenTest(t)
	a := &App{db: db}
	svc := a.localMediaService()
	if svc == nil {
		t.Fatal("localMediaService returned nil")
	}

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "movie.mkv"), []byte("video-data"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	root, err := svc.CreateRoot(ctx, 7, dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.ApplyChanges(ctx, root.ID, []localmedia.Change{{
		Op: localmedia.OpAdded, Entry: localmedia.Entry{
			RelPath: "movie.mkv", Size: 10, Kind: localmedia.KindVideo,
			Key: localmedia.FileKey{Volume: 1, Index: 1},
		},
	}}); err != nil {
		t.Fatal(err)
	}
	if err := svc.ApplyProposals(ctx, root.ID, []localmedia.Proposal{{
		RelPath: "movie.mkv", Kind: "movie", Confidence: 0.95, Source: "nfo",
		Candidates: []localmedia.Candidate{{TMDB: 603, Kind: "movie"}},
	}}); err != nil {
		t.Fatal(err)
	}
	files, err := svc.ListFilesInDir(ctx, root.ID, "")
	if err != nil || len(files) != 1 {
		t.Fatalf("files = %+v, %v", files, err)
	}
	guid := localmedia.GUIDFor(files[0].ID)
	validID := localmedia.ReleaseIDFor(guid)

	// Forged release ID or non-direct protocol must fail with ErrNotAvailable.
	for _, bad := range []core.Release{
		{ID: "forged-id", GUID: guid, Protocol: "direct", Size: 10},
		{ID: validID, GUID: guid, Protocol: core.ProtocolUsenet, Size: 10},
		{ID: validID, GUID: guid, Protocol: "direct", Size: 0},
	} {
		if _, err := a.prepareLocalFile(ctx, bad); !errors.Is(err, core.ErrNotAvailable) {
			t.Fatalf("prepareLocalFile(%+v) = %v, want ErrNotAvailable", bad, err)
		}
	}

	valid := core.Release{ID: validID, GUID: guid, Protocol: "direct", Size: 10}

	// Restricted viewer without library 7 fails cleanly.
	restrictedCtx := core.WithCatalogViewer(ctx, &core.User{ID: 2, AllowedLibraries: []core.LibraryID{99}})
	if _, err := a.prepareLocalFile(restrictedCtx, valid); !errors.Is(err, core.ErrSourceUnavailable) {
		t.Fatalf("restricted prepareLocalFile = %v, want ErrSourceUnavailable", err)
	}

	// Valid granted release for unrestricted viewer returns ETHER-LOCAL payload.
	payload, err := a.prepareLocalFile(ctx, valid)
	if err != nil || !adapters.IsLocalPayload(payload) {
		t.Fatalf("valid prepareLocalFile = %q, %v", string(payload), err)
	}
}
