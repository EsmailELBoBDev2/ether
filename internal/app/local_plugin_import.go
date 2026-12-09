package app

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/localmedia"
)

// One-time import from the retired Local folders plugin (0.4). The
// plugin kept its folders as folder grants and its manual matches
// in plugin KV ("match:[root, top]" -> {"tmdbId", "type"}). On the
// first local-files start after upgrade, readable granted folders
// become Local folders roots and manual matches become folder-level
// overrides (local_imported_matches), then the plugin is disabled.
// Nothing is imported twice, and a folder Ether cannot read is
// skipped, never guessed at.

const localFoldersPluginImport = "local-folders-plugin"

// RetiredLocalFoldersPlugins lists the first-party Local folders
// plugin ids retired in 0.4.
var RetiredLocalFoldersPlugins = []string{"tv.ether.examples.local-folders", "community.local.folders"}

type pluginFolderGrants struct {
	Folders []string `json:"folders"`
}

type pluginManualMatch struct {
	TMDB int64  `json:"tmdbId"`
	Type string `json:"type"`
}

func (a *App) importLocalFoldersPlugin(ctx context.Context) {
	svc := a.localMediaService()
	if svc == nil || a.db == nil || a.libraries == nil {
		return
	}
	done, err := svc.ImportDone(ctx, localFoldersPluginImport)
	if err != nil || done {
		return
	}
	for _, id := range RetiredLocalFoldersPlugins {
		if err := a.importRetiredPlugin(ctx, svc, id); err != nil {
			if a.log != nil {
				a.log.Warn("could not import the old Local folders plugin", "plugin", id, "err", err)
			}
			return // leave the import unmarked so the next start retries
		}
	}
	if err := svc.MarkImportDone(ctx, localFoldersPluginImport); err != nil && a.log != nil {
		a.log.Warn("could not record the Local folders plugin import", "err", err)
	}
}

func (a *App) importRetiredPlugin(ctx context.Context, svc *localmedia.Service, pluginID string) error {
	var installed int
	err := a.db.QueryRowContext(ctx, `SELECT 1 FROM plugins_installed WHERE id=?`, pluginID).Scan(&installed)
	if err != nil {
		return nil // not installed (or plugins not set up): nothing to import
	}
	folders, err := a.retiredPluginFolders(ctx, pluginID)
	if err != nil {
		return err
	}
	rootByPath := map[string]int64{}
	for _, folder := range folders {
		if !filepath.IsAbs(folder) || !readableDir(folder) {
			continue
		}
		rootID, err := a.ensureImportedRoot(ctx, svc, folder)
		if err != nil {
			return err
		}
		rootByPath[filepath.Clean(folder)] = rootID
	}
	if err := a.importRetiredPluginMatches(ctx, svc, pluginID, rootByPath); err != nil {
		return err
	}
	if mgr := a.pluginManager(); mgr != nil {
		if err := mgr.SetEnabled(ctx, pluginID, false); err != nil && a.log != nil {
			a.log.Warn("could not turn off the old Local folders plugin", "plugin", pluginID, "err", err)
		}
	} else if _, err := a.db.ExecContext(ctx, `UPDATE plugins_installed SET enabled=0 WHERE id=?`, pluginID); err != nil {
		return err
	}
	if a.log != nil {
		a.log.Info("imported the old Local folders plugin", "plugin", pluginID, "folders", len(rootByPath))
	}
	return nil
}

// retiredPluginFolders unions the plugin's folder grants with the
// roots its last scan recorded, so no granted folder is lost.
func (a *App) retiredPluginFolders(ctx context.Context, pluginID string) ([]string, error) {
	seen := map[string]bool{}
	var out []string
	add := func(list []string) {
		for _, f := range list {
			f = strings.TrimSpace(f)
			if f != "" && !seen[f] {
				seen[f] = true
				out = append(out, f)
			}
		}
	}
	var grants string
	if err := a.db.QueryRowContext(ctx, `SELECT grants FROM plugins_grants WHERE plugin=?`, pluginID).Scan(&grants); err == nil {
		var g pluginFolderGrants
		if json.Unmarshal([]byte(grants), &g) == nil {
			add(g.Folders)
		}
	}
	var scanned []byte
	if err := a.db.QueryRowContext(ctx, `SELECT value FROM plugins_kv WHERE plugin=? AND kkey='scanned'`, pluginID).Scan(&scanned); err == nil {
		var roots []string
		if json.Unmarshal(scanned, &roots) == nil {
			add(roots)
		}
	}
	return out, nil
}

func (a *App) importRetiredPluginMatches(ctx context.Context, svc *localmedia.Service, pluginID string, rootByPath map[string]int64) error {
	rows, err := a.db.QueryContext(ctx, `SELECT kkey, value FROM plugins_kv WHERE plugin=? AND kkey LIKE 'match:%'`, pluginID)
	if err != nil {
		return nil // no KV table yet: no matches to import
	}
	defer func() { _ = rows.Close() }()
	type kvRow struct {
		key   string
		value []byte
	}
	var stored []kvRow
	for rows.Next() {
		var r kvRow
		if err := rows.Scan(&r.key, &r.value); err != nil {
			return err
		}
		stored = append(stored, r)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, r := range stored {
		var pair []string
		if json.Unmarshal([]byte(strings.TrimPrefix(r.key, "match:")), &pair) != nil || len(pair) != 2 {
			continue
		}
		rootID, ok := rootByPath[filepath.Clean(pair[0])]
		if !ok {
			continue // the folder itself was not readable, so its matches cannot land
		}
		var mm pluginManualMatch
		if json.Unmarshal(r.value, &mm) != nil || mm.TMDB <= 0 {
			continue
		}
		kind := "movie"
		if mm.Type == "series" {
			kind = "episode"
		} else if mm.Type != "movie" {
			continue
		}
		if err := svc.ImportMatch(ctx, localmedia.ImportedMatch{RootID: rootID, Dir: pair[1], TMDB: mm.TMDB, Kind: kind}); err != nil {
			return fmt.Errorf("import manual match for %s: %w", pair[1], err)
		}
	}
	return nil
}

// ensureImportedRoot returns the local root for one imported
// folder, reusing an existing root or adding it to the "Local
// folders" library.
func (a *App) ensureImportedRoot(ctx context.Context, svc *localmedia.Service, folder string) (int64, error) {
	roots, err := svc.ListRoots(ctx, 0)
	if err != nil {
		return 0, err
	}
	for _, r := range roots {
		if sameFolder(r.Path, folder) {
			return r.ID, nil
		}
	}
	libs, err := a.libraries.List(ctx)
	if err != nil {
		return 0, err
	}
	var libID core.LibraryID
	for _, lib := range libs {
		if lib.Source == core.LibraryLocalFolders && lib.Name == "Local folders" {
			libID = lib.ID
			break
		}
	}
	if libID == 0 {
		lib, err := a.libraries.CreateLocalFolders(ctx, "Local folders", core.Presentations{})
		if err != nil {
			return 0, err
		}
		libID = lib.ID
	}
	root, err := svc.CreateRoot(ctx, libID, folder)
	if err != nil {
		return 0, err
	}
	if runner := a.localRunner(); runner != nil {
		runner.AddRoot(localmedia.RootRef{ID: fmt.Sprint(root.ID), Path: root.Path})
		runner.Kick(fmt.Sprint(root.ID))
	}
	return root.ID, nil
}
