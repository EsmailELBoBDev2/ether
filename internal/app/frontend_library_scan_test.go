package app

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/braedonsaunders/ether/internal/collections"
	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/libraries"
	"github.com/braedonsaunders/ether/internal/localmedia"
)

func TestMediaBrowserLibraryPathsFromStoredRoots(t *testing.T) {
	a := arrRootsTestApp(t)
	ctx := context.Background()
	dir := t.TempDir()
	row := config.ArrIntegration{
		ID: "media-compat", Kind: "sonarr", Name: "Sonarr", URL: "http://sonarr.test", APIKey: "fixture",
		ArrSyncSettings: config.ArrSyncSettings{ArrPath: `D:\TV`, EtherPath: dir, RootFolder: `D:\TV`},
	}
	if err := a.cfg.Update(func(c *config.Config) error {
		c.ArrIntegrations = []config.ArrIntegration{row}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	source := core.ArrCatalogueSourcePrefix + row.ID
	arr, err := a.libraries.Create(ctx, "Arr", core.TypeShow, nil, "", core.Presentations{}, libraries.WithCatalogueSources([]string{source}))
	if err != nil {
		t.Fatal(err)
	}
	local, err := a.libraries.CreateLocalFolders(ctx, "Local", core.Presentations{})
	if err != nil {
		t.Fatal(err)
	}
	root, err := a.localMediaService().CreateRoot(ctx, local.ID, dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.ExecContext(ctx, `UPDATE local_roots SET online=1 WHERE id=?`, root.ID); err != nil {
		t.Fatal(err)
	}

	arrKey, localKey := core.ShowKey(123), core.ShowKey(456)
	seedArrSnapshot(t, a, row, collections.ArrItem{ID: 1, Path: `D:\TV\Arr Show`}, arrKey)
	seedArrSnapshot(t, a, row, collections.ArrItem{ID: 2, Path: `D:\TV\Arr Show Extras`}, core.ShowKey(789))
	if _, err := a.db.ExecContext(ctx, `INSERT INTO local_files(id,root_id,relpath,match_state,match_kind,title_key,created_at,updated_at)
		VALUES(1,?,'Local Show/Season 01/episode.mkv','matched','episode',?,1,1)`, root.ID, int64(localKey)); err != nil {
		t.Fatal(err)
	}
	locations, err := a.Locations(ctx)
	wantArr := []string{dir, `D:\TV`}
	slices.Sort(wantArr)
	if err != nil || !slices.Equal(locations[arr.ID], wantArr) ||
		!slices.Equal(locations[local.ID], []string{dir}) || len(locations[1]) != 0 {
		t.Fatalf("locations: %v, %v", locations, err)
	}
	paths, err := a.ItemPaths(ctx, []core.RatingKey{arrKey, localKey, core.MovieKey(1)})
	if err != nil || len(paths) != 2 || paths[arrKey] != `D:\TV\Arr Show` || paths[localKey] != filepath.Join(dir, "Local Show") {
		t.Fatalf("paths: %v, %v", paths, err)
	}
	mappings := a.arrPathMappings(ctx, row)
	for _, path := range []string{`d:\tv\ARR SHOW\Season 1\episode.mkv`, filepath.Join(dir, "Arr Show")} {
		got, err := a.updatedArrIDs(ctx, source, row.URL, mappings, []string{path})
		if err != nil || !slices.Equal(got, []int{1}) {
			t.Fatalf("target %q resolved to %v, %v", path, got, err)
		}
	}
}

func TestMediaBrowserTargetedScanResolvesOnlyRequestedDirectories(t *testing.T) {
	a := arrRootsTestApp(t)
	ctx := context.Background()
	dir := t.TempDir()
	lib, err := a.libraries.CreateLocalFolders(ctx, "Local", core.Presentations{})
	if err != nil {
		t.Fatal(err)
	}
	root, err := a.localMediaService().CreateRoot(ctx, lib.ID, dir)
	if err != nil {
		t.Fatal(err)
	}
	file := writeBackdated(t, dir, "Series/Season 01/episode.mkv", "fixture")
	if _, err := a.db.ExecContext(ctx, `INSERT INTO local_dirs(root_id,relpath) VALUES(?,'Deleted Show')`, root.ID); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "Untouched Show"), 0o755); err != nil {
		t.Fatal(err)
	}
	targets, err := a.mediaScanTargets(ctx, []localmedia.Root{root}, []string{
		file, filepath.Dir(file), filepath.Join(dir, "Deleted Show"), outside,
	})
	if err != nil || len(targets) != 2 ||
		!slices.Contains(targets, mediaScanTarget{root.ID, "Series/Season 01"}) ||
		!slices.Contains(targets, mediaScanTarget{root.ID, "Deleted Show"}) {
		t.Fatalf("targets: %v, %v", targets, err)
	}
}
