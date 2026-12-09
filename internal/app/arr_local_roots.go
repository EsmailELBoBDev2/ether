package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/braedonsaunders/ether/internal/collections"
	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/localmedia"
)

// Arr root discovery (0.4, spec item 9): Ether reads each Arr's root
// folders, works out which folder Ether sees them as by checking known
// files (existence and size), and adds each folder it can read as a
// native Local folders root. Files then scan and play as local-file:
// releases, with Arr identity supplied through localArrForRoot.
//
// Discovery runs when a connection is saved or tested and at the end
// of the existing Arr catalogue sync. It never runs on a client path.

// ArrPathMapping says which folder Ether sees one Arr root folder as.
type ArrPathMapping struct {
	ArrRoot   string `json:"arrRoot"`
	EtherRoot string `json:"etherRoot"`
	Manual    bool   `json:"manual,omitempty"`
}

// ArrRootDiscovery is the outcome for one connection. Unseen lists
// Arr root folders Ether could not find a readable folder for.
type ArrRootDiscovery struct {
	ConnectionID string           `json:"connectionId"`
	Mappings     []ArrPathMapping `json:"mappings"`
	Unseen       []string         `json:"unseen,omitempty"`
}

// arrStatSize reports a regular file's size; ok is false when the
// path is missing or not a regular file.
type arrStatSize func(absPath string) (size int64, ok bool)

func osArrStatSize(absPath string) (int64, bool) {
	fi, err := os.Stat(absPath)
	if err != nil || !fi.Mode().IsRegular() {
		return 0, false
	}
	return fi.Size(), true
}

const maxArrDiscoveryChecks = 8

// DiscoverArrMappings works out the Arr root -> Ether root mapping
// for one connection. It is pure apart from stat, so tests can drive
// it with a fake filesystem. The owner's manual mapping (row.ArrPath
// -> row.EtherPath) always wins. A discovered mapping is accepted
// only when real files check out: at least one known file present
// with the size the Arr recorded, no present file with a different
// size, and at least half of the sampled files present.
func DiscoverArrMappings(row config.ArrIntegration, arrRoots []string, known []collections.ArrKnownFile, localRoots []string, stat arrStatSize) ArrRootDiscovery {
	out := ArrRootDiscovery{ConnectionID: row.ID}
	if stat == nil {
		stat = osArrStatSize
	}
	// Group sampled known files by the Arr root that contains them.
	samples := map[string][]collections.ArrKnownFile{}
	for _, f := range known {
		raw := slashArrPath(f.Path)
		best := ""
		for _, root := range arrRoots {
			if _, ok := relativeArrPath(root, raw); ok && len(root) > len(best) {
				best = root
			}
		}
		if best != "" && len(samples[best]) < maxArrDiscoveryChecks {
			samples[best] = append(samples[best], f)
		}
	}
	for _, arrRoot := range arrRoots {
		arrRoot = strings.TrimRight(slashArrPath(arrRoot), "/")
		if arrRoot == "" {
			continue
		}
		// The owner's manual mapping wins, checked only for
		// readability by the caller before it becomes a root.
		if ether := manualEtherRoot(row, arrRoot); ether != "" {
			out.Mappings = append(out.Mappings, ArrPathMapping{ArrRoot: arrRoot, EtherRoot: ether, Manual: true})
			continue
		}
		files := samples[arrRoot]
		if len(files) == 0 {
			// Nothing to check against: no evidence, no mapping.
			out.Unseen = append(out.Unseen, arrRoot)
			continue
		}
		found := ""
		for _, candidate := range arrCandidateRoots(arrRoot, localRoots) {
			if mappingChecksOut(arrRoot, candidate, files, stat) {
				found = candidate
				break
			}
		}
		if found == "" {
			out.Unseen = append(out.Unseen, arrRoot)
			continue
		}
		out.Mappings = append(out.Mappings, ArrPathMapping{ArrRoot: arrRoot, EtherRoot: found})
	}
	sort.Slice(out.Mappings, func(i, j int) bool { return out.Mappings[i].ArrRoot < out.Mappings[j].ArrRoot })
	sort.Strings(out.Unseen)
	return out
}

// manualEtherRoot maps one Arr root through the owner's saved
// ArrPath -> EtherPath mapping, or "" when it does not apply.
func manualEtherRoot(row config.ArrIntegration, arrRoot string) string {
	if row.ArrPath == "" || row.EtherPath == "" {
		return ""
	}
	from := strings.TrimRight(slashArrPath(row.ArrPath), "/")
	root := strings.TrimRight(slashArrPath(arrRoot), "/")
	switch {
	case root == from:
		return filepath.Clean(row.EtherPath)
	case strings.HasPrefix(root, from+"/"):
		rel := strings.TrimPrefix(root, from+"/")
		if !filepath.IsLocal(filepath.FromSlash(rel)) {
			return ""
		}
		return filepath.Join(row.EtherPath, filepath.FromSlash(rel))
	}
	return ""
}

// arrCandidateRoots lists the Ether folders worth trying for one Arr
// root: the same path, each existing Local folders root, each Local
// folders root aligned by the longest shared path suffix (the usual
// container mount difference, /data/media/movies vs
// /mnt/media/movies), and the Arr root's last segment under each
// Local folders root's parent.
func arrCandidateRoots(arrRoot string, localRoots []string) []string {
	seen := map[string]bool{}
	var out []string
	add := func(p string) {
		p = filepath.Clean(p)
		if p != "" && !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	add(filepath.FromSlash(arrRoot))
	arrSegs := strings.Split(strings.Trim(arrRoot, "/"), "/")
	for _, local := range localRoots {
		add(local)
		localSegs := strings.Split(strings.Trim(filepath.ToSlash(local), "/"), "/")
		// Longest shared suffix: the Ether root that shares the
		// tail of the Arr root.
		shared := 0
		for shared < len(arrSegs) && shared < len(localSegs) &&
			arrSegs[len(arrSegs)-1-shared] == localSegs[len(localSegs)-1-shared] {
			shared++
		}
		if shared > 0 && shared < len(arrSegs) {
			// Local root covers the tail; files sit under the
			// next Arr segment up.
			add(local)
		}
		if len(arrSegs) > 0 {
			add(filepath.Join(filepath.Dir(local), arrSegs[len(arrSegs)-1]))
		}
	}
	return out
}

func mappingChecksOut(arrRoot, etherRoot string, files []collections.ArrKnownFile, stat arrStatSize) bool {
	verified, present := 0, 0
	for _, f := range files {
		rel, ok := relativeArrPath(arrRoot, slashArrPath(f.Path))
		if !ok {
			continue
		}
		size, exists := stat(filepath.Join(etherRoot, filepath.FromSlash(rel)))
		if !exists {
			continue
		}
		present++
		if f.Size > 0 && size != f.Size {
			return false // a real file of the wrong size: wrong folder
		}
		verified++
	}
	return verified > 0 && present*2 >= len(files)
}

// readableDir reports whether Ether can list a folder.
func readableDir(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil || !fi.IsDir() {
		return false
	}
	_, err = f.Readdirnames(1)
	return err == nil || err == io.EOF
}

// storedArrKnownFiles samples known files from the stored snapshot
// for one connection. It reads stored rows only; no Arr round trips.
func (a *App) storedArrKnownFiles(ctx context.Context, row config.ArrIntegration, limit int) ([]collections.ArrKnownFile, error) {
	source := core.CatalogueSourceStorageKey(core.ArrCatalogueSourcePrefix + row.ID)
	rows, err := a.db.QueryContext(ctx, `SELECT data FROM arr_titles WHERE source_id=? AND arr_url=?`, source, row.URL)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []collections.ArrKnownFile
	for rows.Next() {
		var data string
		if err := rows.Scan(&data); err != nil {
			return nil, err
		}
		var item collections.ArrItem
		if json.Unmarshal([]byte(data), &item) != nil {
			continue
		}
		out = append(out, item.KnownFiles()...)
		if len(out) >= limit {
			break
		}
	}
	return out, rows.Err()
}

// computeArrDiscovery works out the mappings for one connection
// without storing anything or creating roots (the Test button's
// view of a connection that may never be saved).
func (a *App) computeArrDiscovery(ctx context.Context, row config.ArrIntegration) (ArrRootDiscovery, error) {
	if a.db == nil || row.Disabled {
		return ArrRootDiscovery{ConnectionID: row.ID}, nil
	}
	folders, err := collections.ReadArrRootFolders(ctx, row)
	if err != nil {
		return ArrRootDiscovery{}, err
	}
	arrRoots := make([]string, 0, len(folders))
	for _, f := range folders {
		arrRoots = append(arrRoots, f.Path)
	}
	known, err := a.storedArrKnownFiles(ctx, row, 512)
	if err != nil {
		return ArrRootDiscovery{}, err
	}
	var localRoots []string
	svc := a.localMediaService()
	if svc != nil {
		roots, err := svc.ListRoots(ctx, 0)
		if err != nil {
			return ArrRootDiscovery{}, err
		}
		for _, r := range roots {
			localRoots = append(localRoots, r.Path)
		}
	}
	disc := DiscoverArrMappings(row, arrRoots, known, localRoots, nil)
	// A mapping only becomes a root when Ether can read the folder.
	kept := disc.Mappings[:0]
	for _, m := range disc.Mappings {
		if readableDir(m.EtherRoot) {
			kept = append(kept, m)
		} else {
			disc.Unseen = append(disc.Unseen, m.ArrRoot)
		}
	}
	disc.Mappings = kept
	sort.Strings(disc.Unseen)
	return disc, nil
}

// discoverArrLocalRoots runs discovery for one connection, stores
// the result, and makes every readable Ether folder a Local folders
// root. Best effort by design: callers log and move on.
func (a *App) discoverArrLocalRoots(ctx context.Context, row config.ArrIntegration) (ArrRootDiscovery, error) {
	disc, err := a.computeArrDiscovery(ctx, row)
	if err != nil {
		return disc, err
	}
	if err := a.storeArrLocalRoots(ctx, disc); err != nil {
		return disc, err
	}
	if svc := a.localMediaService(); svc != nil {
		for _, m := range disc.Mappings {
			if err := a.ensureArrLocalRoot(ctx, svc, row, m); err != nil && a.log != nil {
				a.log.Warn("could not add the Arr folder as a local folder", "connection", row.ID, "folder", m.EtherRoot, "err", err)
			}
		}
	}
	if moved, merr := a.migrateArrFileReleases(ctx); merr != nil {
		if a.log != nil {
			a.log.Warn("could not move saved Arr file choices yet", "err", merr)
		}
	} else if moved > 0 && a.resolver != nil {
		a.resolver.ReloadStoredChoices(ctx)
	}
	return disc, nil
}

// migrateArrFileReleases moves stored release references from the
// retired arr-file: releases onto the matching local-file: release
// (0.4). It covers owner pins (resolver_pins), remembered viewer
// choices (resolver_viewer_choices) and resume rows
// (playback_resume). Watch state and history are keyed by title,
// not by release, so they need no move. A row whose file has not
// been scanned yet is left untouched and retried on the next Arr
// sync; nothing is deleted on uncertainty. It returns how many
// rows were rewritten.
func (a *App) migrateArrFileReleases(ctx context.Context) (int, error) {
	svc := a.localMediaService()
	if svc == nil || a.db == nil {
		return 0, nil
	}
	moved := 0
	for _, table := range []string{"resolver_pins", "resolver_viewer_choices", "playback_resume"} {
		n, err := a.migrateArrFileTable(ctx, svc, table)
		if err != nil {
			if strings.Contains(err.Error(), "no such table") || strings.Contains(err.Error(), "does not exist") {
				continue
			}
			return moved, err
		}
		moved += n
	}
	return moved, nil
}

func (a *App) migrateArrFileTable(ctx context.Context, svc *localmedia.Service, table string) (int, error) {
	rows, err := a.db.QueryContext(ctx, `SELECT rating_key, release_id, release_json FROM `+table+` WHERE release_json LIKE '%arr-file:%'`)
	if err != nil {
		return 0, err
	}
	type pending struct {
		key       core.RatingKey
		releaseID string
		rel       core.Release
	}
	var todo []pending
	for rows.Next() {
		var keyInt int64
		var id, data string
		if err := rows.Scan(&keyInt, &id, &data); err != nil {
			_ = rows.Close()
			return 0, err
		}
		var rel core.Release
		if json.Unmarshal([]byte(data), &rel) != nil || !strings.HasPrefix(rel.GUID, "arr-file:") {
			continue
		}
		todo = append(todo, pending{key: core.RatingKey(keyInt), releaseID: id, rel: rel})
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return 0, err
	}
	_ = rows.Close()

	moved := 0
	for _, p := range todo {
		replacement, ok := a.localReplacementForArrRelease(ctx, svc, p.key, p.rel)
		if !ok {
			continue
		}
		data, err := json.Marshal(replacement)
		if err != nil {
			return moved, err
		}
		res, err := a.db.ExecContext(ctx, `UPDATE `+table+` SET release_id=?, release_json=? WHERE rating_key=? AND release_id=?`,
			replacement.ID, string(data), int64(p.key), p.releaseID)
		if err != nil {
			return moved, err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			moved++
		}
	}
	return moved, nil
}

// localReplacementForArrRelease finds the local-file release for
// the same title and file: same file name wins, then same size,
// then a single candidate. Anything ambiguous is left alone.
func (a *App) localReplacementForArrRelease(ctx context.Context, svc *localmedia.Service, key core.RatingKey, old core.Release) (core.Release, bool) {
	tmdb := key.TMDB()
	if tmdb == 0 {
		return core.Release{}, false
	}
	var id localmedia.TitleIdentity
	season, episode := -1, 0
	switch key.Kind() {
	case core.KindMovie:
		id = localmedia.IdentityFromIDs(core.IDs{TMDB: tmdb}, "movie")
	case core.KindEpisode:
		id = localmedia.IdentityFromIDs(core.IDs{TMDB: tmdb}, "episode")
		season, episode = key.Season(), key.Episode()
	default:
		return core.Release{}, false
	}
	candidates, err := svc.LocalReleases(ctx, id, season, episode)
	if err != nil || len(candidates) == 0 {
		return core.Release{}, false
	}
	for _, c := range candidates {
		if c.Name == old.Name {
			return c, true
		}
	}
	if old.Size > 0 {
		var bySize []core.Release
		for _, c := range candidates {
			if c.Size == old.Size {
				bySize = append(bySize, c)
			}
		}
		if len(bySize) == 1 {
			return bySize[0], true
		}
	}
	if len(candidates) == 1 {
		return candidates[0], true
	}
	return core.Release{}, false
}

func (a *App) storeArrLocalRoots(ctx context.Context, disc ArrRootDiscovery) error {
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `DELETE FROM arr_local_roots WHERE connection_id=?`, disc.ConnectionID); err != nil {
		return err
	}
	now := time.Now().Unix()
	for _, m := range disc.Mappings {
		manual := 0
		if m.Manual {
			manual = 1
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO arr_local_roots(connection_id,arr_root,ether_root,manual,updated_at) VALUES(?,?,?,?,?)`,
			disc.ConnectionID, m.ArrRoot, m.EtherRoot, manual, now); err != nil {
			return err
		}
	}
	for _, unseen := range disc.Unseen {
		if _, err := tx.ExecContext(ctx, `INSERT INTO arr_local_roots(connection_id,arr_root,ether_root,manual,updated_at) VALUES(?,?,?,0,?) ON CONFLICT DO NOTHING`,
			disc.ConnectionID, unseen, "", now); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// arrPathMappings returns the mappings localArrForRoot translates
// with: the owner's manual mapping first, then stored discoveries.
func (a *App) arrPathMappings(ctx context.Context, row config.ArrIntegration) []ArrPathMapping {
	var out []ArrPathMapping
	if row.ArrPath != "" && row.EtherPath != "" {
		out = append(out, ArrPathMapping{
			ArrRoot:   strings.TrimRight(slashArrPath(row.ArrPath), "/"),
			EtherRoot: filepath.Clean(row.EtherPath), Manual: true,
		})
	}
	if a.db == nil {
		return out
	}
	rows, err := a.db.QueryContext(ctx, `SELECT arr_root,ether_root,manual FROM arr_local_roots WHERE connection_id=? AND ether_root<>'' ORDER BY manual DESC, LENGTH(arr_root) DESC`, row.ID)
	if err != nil {
		return out
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var m ArrPathMapping
		var manual int
		if err := rows.Scan(&m.ArrRoot, &m.EtherRoot, &manual); err != nil {
			return out
		}
		m.Manual = manual != 0
		duplicate := false
		for _, have := range out {
			if have.ArrRoot == m.ArrRoot && have.EtherRoot == m.EtherRoot {
				duplicate = true
			}
		}
		if !duplicate {
			out = append(out, m)
		}
	}
	return out
}

// arrFolderError is the plain-words connection status for root
// folders Ether cannot see, e.g. "Ether can't see Radarr's folder
// /movies". Empty when every folder is mapped or none are known.
func (a *App) arrFolderError(ctx context.Context, row config.ArrIntegration) string {
	if a.db == nil || row.Disabled {
		return ""
	}
	rows, err := a.db.QueryContext(ctx, `SELECT arr_root FROM arr_local_roots WHERE connection_id=? AND ether_root='' ORDER BY arr_root`, row.ID)
	if err != nil {
		return ""
	}
	defer func() { _ = rows.Close() }()
	var unseen []string
	for rows.Next() {
		var root string
		if err := rows.Scan(&root); err != nil {
			return ""
		}
		unseen = append(unseen, root)
	}
	if len(unseen) == 0 {
		return ""
	}
	return fmt.Sprintf("Ether can't see %s's folder %s", row.Brand(), strings.Join(unseen, ", "))
}

// ensureArrLocalRoot makes one mapped Ether folder a Local folders
// root: an existing root is used as-is, otherwise the folder joins
// the "Movies on disk" / "Shows on disk" library for its kind.
func (a *App) ensureArrLocalRoot(ctx context.Context, svc *localmedia.Service, row config.ArrIntegration, m ArrPathMapping) error {
	roots, err := svc.ListRoots(ctx, 0)
	if err != nil {
		return err
	}
	for _, r := range roots {
		if sameFolder(r.Path, m.EtherRoot) {
			return nil
		}
	}
	if a.libraries == nil {
		return fmt.Errorf("libraries unavailable")
	}
	name := "Movies on disk"
	if row.Kind == "sonarr" {
		name = "Shows on disk"
	}
	libs, err := a.libraries.List(ctx)
	if err != nil {
		return err
	}
	var libID core.LibraryID
	for _, lib := range libs {
		if lib.Source == core.LibraryLocalFolders && lib.Name == name {
			libID = lib.ID
			break
		}
	}
	if libID == 0 {
		lib, err := a.libraries.CreateLocalFolders(ctx, name, core.Presentations{})
		if err != nil {
			return err
		}
		libID = lib.ID
	}
	root, err := svc.CreateRoot(ctx, libID, m.EtherRoot)
	if err != nil {
		return err
	}
	if runner := a.localRunner(); runner != nil {
		runner.AddRoot(localmedia.RootRef{ID: fmt.Sprint(root.ID), Path: root.Path})
		runner.Kick(fmt.Sprint(root.ID))
	}
	return nil
}

// localTitleFileIssue reports, for the Arr title facts, whether a
// title the Arr has on disk is playable as a native local file:
// "" when a matched local file is on an online root, "mapping"
// when Ether cannot see one of the connection's folders, and
// "unknown" while no local file has been matched yet (the first
// scan may still be running, so it never claims "unreachable").
func (a *App) localTitleFileIssue(ctx context.Context, row config.ArrIntegration, title *core.Title) string {
	svc := a.localMediaService()
	if svc == nil || title == nil {
		return "unknown"
	}
	id := localmedia.IdentityFromIDs(title.IDs, string(title.Type))
	if title.Type == core.TypeMovie {
		if svc.HasLocalFile(ctx, id, -1, 0) {
			return ""
		}
	} else if title.Type == core.TypeShow {
		if svc.HasLocalFile(ctx, id, 1, 1) || a.hasAnyLocalEpisode(ctx, id) {
			return ""
		}
	}
	if a.arrFolderError(ctx, row) != "" {
		return "mapping"
	}
	return "unknown"
}

// hasAnyLocalEpisode reports whether any episode file is matched to
// a show identity, without naming a season or episode.
func (a *App) hasAnyLocalEpisode(ctx context.Context, id localmedia.TitleIdentity) bool {
	if a.db == nil || id.TMDB == 0 {
		return false
	}
	var one int
	err := a.db.QueryRowContext(ctx, `SELECT 1 FROM local_files WHERE match_state='matched' AND match_kind='episode' AND tmdb=? AND missing_since=0 LIMIT 1`, id.TMDB).Scan(&one)
	return err == nil && one == 1
}

// arrEventDirs translates the Arr paths a webhook named into
// targeted rescans: (root id, directory relative to the root)
// pairs, deduplicated. An existing folder rescans itself; anything
// else rescans its parent folder, so a deleted file or folder is
// seen by the scan that walks the parent.
func (a *App) arrEventDirs(ctx context.Context, row config.ArrIntegration, paths []string) [][2]string {
	svc := a.localMediaService()
	if svc == nil || len(paths) == 0 {
		return nil
	}
	mappings := a.arrPathMappings(ctx, row)
	if len(mappings) == 0 {
		return nil
	}
	roots, err := svc.ListRoots(ctx, 0)
	if err != nil {
		return nil
	}
	seen := map[[2]string]bool{}
	var out [][2]string
	for _, raw := range paths {
		var etherAbs string
		for _, m := range mappings {
			if rel, ok := relativeArrPath(m.ArrRoot, slashArrPath(raw)); ok {
				etherAbs = filepath.Join(m.EtherRoot, filepath.FromSlash(rel))
				break
			}
			if strings.TrimRight(slashArrPath(raw), "/") == m.ArrRoot {
				etherAbs = m.EtherRoot
				break
			}
		}
		if etherAbs == "" {
			continue
		}
		dir := etherAbs
		if fi, err := os.Stat(etherAbs); err != nil || !fi.IsDir() {
			dir = filepath.Dir(etherAbs)
		}
		for _, root := range roots {
			rel, err := filepath.Rel(filepath.Clean(root.Path), dir)
			if err != nil {
				continue
			}
			if rel == "." {
				rel = ""
			}
			if rel != "" && !filepath.IsLocal(rel) {
				continue
			}
			pair := [2]string{fmt.Sprint(root.ID), filepath.ToSlash(rel)}
			if !seen[pair] {
				seen[pair] = true
				out = append(out, pair)
			}
			break
		}
	}
	return out
}

// rescanArrEventFolders turns one Arr webhook into targeted
// rescans of the folders it named, never a full scan.
func (a *App) rescanArrEventFolders(ctx context.Context, row config.ArrIntegration, paths []string) {
	runner := a.localRunner()
	if runner == nil {
		return
	}
	for _, pair := range a.arrEventDirs(ctx, row, paths) {
		runner.KickDir(pair[0], pair[1])
	}
}

func sameFolder(a, b string) bool {
	clean := func(p string) string {
		if resolved, err := filepath.EvalSymlinks(p); err == nil {
			p = resolved
		}
		return filepath.Clean(p)
	}
	return clean(a) == clean(b)
}
