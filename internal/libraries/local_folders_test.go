package libraries_test

import (
	"context"
	"testing"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/libraries"
	"github.com/braedonsaunders/ether/internal/store"
)

func TestCreateLocalFoldersLibrary(t *testing.T) {
	ctx := context.Background()
	db := store.OpenTest(t)
	svc, err := libraries.New(ctx, db, libraries.Options{})
	if err != nil {
		t.Fatal(err)
	}
	lib, err := svc.CreateLocalFolders(ctx, "Home Videos and Rips", core.Presentations{})
	if err != nil {
		t.Fatal(err)
	}
	if lib.Source != core.LibraryLocalFolders || lib.MediaType != "" {
		t.Fatalf("lib = %+v", lib)
	}
	want := core.LocalCatalogueSource(lib.ID)
	if len(lib.Sources) != 1 || lib.Sources[0] != want {
		t.Fatalf("sources = %v, want [%s]", lib.Sources, want)
	}
	got, err := svc.Get(ctx, lib.ID)
	if err != nil || got.Source != core.LibraryLocalFolders {
		t.Fatalf("reload = %+v, %v", got, err)
	}
}
