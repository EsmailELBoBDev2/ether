package localmedia

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/releaseparse"
)

// GUIDPrefix namespaces native local-file releases: "local-file:<file id>".
const GUIDPrefix = "local-file:"

func GUIDFor(fileID int64) string { return GUIDPrefix + strconv.FormatInt(fileID, 10) }

// ReleaseIDFor returns the deterministic release ID for a local-file GUID.
func ReleaseIDFor(guid string) string {
	return fmt.Sprintf("local:%x", sha256.Sum256([]byte(guid)))
}

// ParseGUID extracts the file id from a local-file GUID.
func ParseGUID(guid string) (int64, bool) {
	rest, ok := strings.CutPrefix(guid, GUIDPrefix)
	if !ok {
		return 0, false
	}
	id, err := strconv.ParseInt(rest, 10, 64)
	return id, err == nil && id > 0
}

// identityMatchCTE builds a UNION CTE over only the non-zero identity keys
// present in id. Each branch repeats the partial-index predicate so SQLite
// and PostgreSQL use covering index searches rather than scanning local_files.
func identityMatchCTE(id TitleIdentity) (string, []any, bool) {
	var branches []string
	var args []any
	if id.Key != 0 {
		branches = append(branches, `SELECT id FROM local_files WHERE match_state='matched' AND title_key<>0 AND title_key=?`)
		args = append(args, int64(id.Key))
	}
	if id.TMDB != 0 {
		branches = append(branches, `SELECT id FROM local_files WHERE match_state='matched' AND tmdb<>0 AND tmdb=?`)
		args = append(args, id.TMDB)
	}
	if id.IMDB != "" {
		branches = append(branches, `SELECT id FROM local_files WHERE match_state='matched' AND imdb<>'' AND imdb=?`)
		args = append(args, id.IMDB)
	}
	if id.TVDB != 0 {
		branches = append(branches, `SELECT id FROM local_files WHERE match_state='matched' AND tvdb<>0 AND tvdb=?`)
		args = append(args, id.TVDB)
	}
	if id.AniDB != 0 {
		branches = append(branches, `SELECT id FROM local_files WHERE match_state='matched' AND anidb<>0 AND anidb=?`)
		args = append(args, id.AniDB)
	}
	if len(branches) == 0 {
		return "", nil, false
	}
	return `WITH matches(id) AS (` + strings.Join(branches, ` UNION `) + `) `, args, true
}

func (s *Service) effectiveAllowedLibraries(ctx context.Context, matchKind string) ([]core.LibraryID, bool) {
	allowed, restricted := core.CatalogViewerAllowedLibraries(ctx)
	if !restricted {
		return nil, false
	}
	if matchKind == "" || s.expandAllowedLibraries == nil {
		return allowed, true
	}
	extra := s.expandAllowedLibraries(ctx, allowed, matchKind)
	if len(extra) == 0 {
		return allowed, true
	}
	out := slices.Clone(allowed)
	for _, id := range extra {
		if !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out, true
}

func (s *Service) appendAllowedLibrariesFilter(ctx context.Context, matchKind, q string, args []any) (string, []any) {
	allowed, restricted := s.effectiveAllowedLibraries(ctx, matchKind)
	if !restricted {
		return q, args
	}
	placeholders := make([]string, len(allowed))
	for i, libID := range allowed {
		placeholders[i] = "?"
		args = append(args, int64(libID))
	}
	return q + ` AND r.library_id IN (` + strings.Join(placeholders, ",") + `)`, args
}

type releaseLookup struct {
	id              TitleIdentity
	season, episode int
}

// LocalReleases offers the available, matched local files for one movie or
// episode. Viewer library grants apply before any release is exposed.
func (s *Service) LocalReleases(ctx context.Context, id TitleIdentity, season, episode int) ([]core.Release, error) {
	lookup := releaseLookup{id, season, episode}
	releases, err := s.localReleaseBatch(ctx, []releaseLookup{lookup})
	return releases[lookup], err
}

// localReleaseBatch shares one statement across a page of indexed lookups.
// The same filters apply on detail and list reads.
func (s *Service) localReleaseBatch(ctx context.Context, lookups []releaseLookup) (map[releaseLookup][]core.Release, error) {
	out := make(map[releaseLookup][]core.Release, len(lookups))
	for batch := range slices.Chunk(lookups, 80) {
		if err := s.readLocalReleaseBatch(ctx, batch, out); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (s *Service) readLocalReleaseBatch(ctx context.Context, batch []releaseLookup, out map[releaseLookup][]core.Release) error {
	var queries []string
	var args []any
	movieLibraries, movieRestricted := s.effectiveAllowedLibraries(ctx, "movie")
	episodeLibraries, episodeRestricted := s.effectiveAllowedLibraries(ctx, "episode")
	for i, lookup := range batch {
		out[lookup] = nil
		cte, identityArgs, ok := identityMatchCTE(lookup.id)
		if !ok {
			continue
		}
		columns, episodeJoin := "-1 AS ep_season, 0 AS episode", ""
		filter := "f.match_kind='movie'"
		allowed, restricted := movieLibraries, movieRestricted
		if lookup.season >= 0 {
			columns = "COALESCE(ep.season, -1) AS ep_season, COALESCE(ep.episode, 0) AS episode"
			episodeJoin = "LEFT JOIN local_file_episodes ep ON ep.file_id=f.id"
			filter = `f.match_kind='episode' AND EXISTS (SELECT 1 FROM local_file_episodes e
				WHERE e.file_id=f.id AND e.season=? AND e.episode=?)`
			allowed, restricted = episodeLibraries, episodeRestricted
		}
		q := cte + `SELECT ` + strconv.Itoa(i) + ` AS request, f.id, f.root_id, f.relpath, f.size, f.mtime, f.match_kind,
			f.season, f.edition, f.probe, f.kind, ` + columns + `
			FROM matches m JOIN local_files f ON f.id=m.id
			JOIN local_roots r ON r.id=f.root_id
			` + episodeJoin + `
			WHERE r.online<>0 AND f.match_state='matched' AND f.missing_since=0 AND f.unreadable=0 AND (f.size>0 OR f.kind=?)
			AND f.kind IN (?, ?, ?) AND ` + filter
		args = append(args, identityArgs...)
		args = append(args, int(KindDisc), int(KindVideo), int(KindDisc), int(KindStrm))
		if lookup.season >= 0 {
			args = append(args, lookup.season, lookup.episode)
		}
		if restricted && len(allowed) == 0 {
			continue
		}
		if restricted {
			q += ` AND r.library_id IN (` + personalPlaceholders(len(allowed)) + `)`
			for _, id := range allowed {
				args = append(args, int64(id))
			}
		}
		queries = append(queries, `SELECT * FROM (`+q+`) AS matched`)
	}
	if len(queries) == 0 {
		return nil
	}
	// Stacked parts contribute their total only if every stored part remains
	// present. Keep this in the page statement so matching files do not add
	// lookups of their own.
	q := `SELECT m.request,m.id,m.relpath,m.size,m.mtime,m.match_kind,m.season,m.edition,m.probe,m.kind,m.ep_season,m.episode,
		(SELECT CASE WHEN COUNT(*)>1 AND COUNT(pf.id)=COUNT(*) THEN SUM(pf.size) ELSE 0 END
		 FROM local_file_parts p LEFT JOIN local_files pf
		   ON pf.root_id=m.root_id AND pf.relpath=p.relpath AND pf.missing_since=0
		 WHERE p.file_id=m.id)
		FROM (` + strings.Join(queries, " UNION ALL ") + `) AS m
		ORDER BY m.request,m.size DESC,m.id,m.ep_season,m.episode`
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	var (
		lastRequest = -1
		lastFile    int64
		release     core.Release
	)
	flush := func() {
		if lastRequest < 0 {
			return
		}
		lookup := batch[lastRequest]
		if release.Category == 5000 && len(release.Info.Episodes) == 0 && lookup.episode > 0 {
			release.Info.Episodes = []int{lookup.episode}
		}
		out[lookup] = append(out[lookup], release)
	}
	for rows.Next() {
		var request, season, kind, epSeason, episode int
		var fileID, size, mtime, partsSize int64
		var rel, matchKind, edition string
		var probe *string
		if err := rows.Scan(&request, &fileID, &rel, &size, &mtime, &matchKind, &season, &edition, &probe, &kind,
			&epSeason, &episode, &partsSize); err != nil {
			return err
		}
		if request != lastRequest || fileID != lastFile {
			flush()
			lastRequest, lastFile = request, fileID
			lookup := batch[request]
			name, guid := path.Base(rel), GUIDFor(fileID)
			info := releaseparse.Parse(name)
			if edition != "" {
				info.Edition = edition
			}
			if Kind(kind) == KindStrm {
				size = 0
			}
			if probe != nil {
				if p, ok := ParseProbe(*probe); ok {
					p.ApplyTo(&info)
					if size <= 0 && p.Info.Size > 0 {
						size = p.Info.Size
					}
				}
			}
			category := 2000
			if matchKind == "episode" {
				category = 5000
				info.Seasons, info.Episodes = []int{season}, nil
				info.FullSeason, info.AirDate = false, ""
			}
			release = core.Release{
				ID: ReleaseIDFor(guid), GUID: guid, Name: name, Indexer: "Local files", Protocol: "direct",
				Size: max(size, partsSize), Info: info, Category: category,
				TitleIDs: core.IDs{TMDB: lookup.id.TMDB, IMDB: lookup.id.IMDB, TVDB: lookup.id.TVDB}, TitleIDsEchoed: true,
				PubDate: nanoOrZero(mtime), Grabs: 1_000_000,
			}
		}
		if matchKind == "episode" && epSeason == season && episode > 0 {
			release.Info.Episodes = append(release.Info.Episodes, episode)
		}
	}
	flush()
	return rows.Err()
}

// partsTotalSize sums the stored sizes of a file's stacked parts in
// its own root (one indexed read per part; parts are few).
func (s *Service) partsTotalSize(ctx context.Context, fileID int64, parts []string) (int64, error) {
	f, err := s.GetFile(ctx, fileID)
	if err != nil {
		return 0, err
	}
	var total int64
	for _, rel := range parts {
		var size int64
		err := s.db.QueryRowContext(ctx, `SELECT size FROM local_files WHERE root_id=? AND relpath=? AND missing_since=0`,
			f.RootID, rel).Scan(&size)
		if err != nil {
			return total, err
		}
		total += size
	}
	return total, nil
}

// HasLocalFile is the presence check: one indexed query, no filesystem I/O.
func (s *Service) HasLocalFile(ctx context.Context, id TitleIdentity, season, episode int) bool {
	cte, args, ok := identityMatchCTE(id)
	if !ok {
		return false
	}
	q := cte + `SELECT 1
		FROM matches m
		JOIN local_files f ON f.id=m.id
		JOIN local_roots r ON r.id=f.root_id
		WHERE r.online<>0 AND f.match_state='matched' AND f.missing_since=0 AND f.unreadable=0 AND (f.size>0 OR f.kind=?)
		AND f.kind IN (?, ?, ?)`
	args = append(args, int(KindDisc), int(KindVideo), int(KindDisc), int(KindStrm))
	matchKind := "episode"
	if season < 0 {
		q += ` AND f.match_kind='movie'`
		matchKind = "movie"
	} else {
		q += ` AND f.match_kind='episode' AND EXISTS (SELECT 1 FROM local_file_episodes e
			WHERE e.file_id=f.id AND e.season=? AND e.episode=?)`
		args = append(args, season, episode)
	}
	q, args = s.appendAllowedLibrariesFilter(ctx, matchKind, q, args)
	q += ` LIMIT 1`
	var one int
	err := s.db.QueryRowContext(ctx, q, args...).Scan(&one)
	return err == nil && one == 1
}

func identityForSearch(req core.SearchRequest) (TitleIdentity, int, int, bool) {
	switch req.Type {
	case core.TypeMovie:
		return IdentityFromIDs(req.IDs, "movie"), -1, 0, true
	case core.TypeEpisode:
		return IdentityFromIDs(req.IDs, "episode"), req.Season, req.Episode, true
	}
	return TitleIdentity{}, 0, 0, false
}

type releasePageKey struct{}

type releasePage struct {
	service  *Service
	allowed  []core.LibraryID
	releases map[releaseLookup][]core.Release
}

// WithReleasePage preloads native local file matches for a rendered page.
// A failed preload leaves the ordinary indexed reads available.
func (s *Service) WithReleasePage(ctx context.Context, requests []core.SearchRequest) context.Context {
	var lookups []releaseLookup
	seen := make(map[releaseLookup]bool, len(requests))
	for _, req := range requests {
		id, season, episode, ok := identityForSearch(req)
		key := releaseLookup{id, season, episode}
		if ok && !req.ReleaseAliasesOnly && !seen[key] {
			lookups = append(lookups, key)
			seen[key] = true
		}
	}
	if len(lookups) == 0 {
		return ctx
	}
	releases, err := s.localReleaseBatch(ctx, lookups)
	if err != nil {
		s.log.DebugContext(ctx, "local release page lookup failed", "err", err)
		return ctx
	}
	allowed, _ := core.CatalogViewerAllowedLibraries(ctx)
	return context.WithValue(ctx, releasePageKey{}, releasePage{s, slices.Clone(allowed), releases})
}

func (s *Service) releasePageMatch(ctx context.Context, id TitleIdentity, season, episode int) ([]core.Release, bool) {
	page, ok := ctx.Value(releasePageKey{}).(releasePage)
	allowed, _ := core.CatalogViewerAllowedLibraries(ctx)
	if !ok || page.service != s || !slices.Equal(page.allowed, allowed) {
		return nil, false
	}
	releases, found := page.releases[releaseLookup{id, season, episode}]
	return releases, found
}

// ReleasesForSearch adapts LocalReleases to a resolver SearchRequest, the
// shape the Arr local-file lookup takes today (App.arrLocalReleases).
// Errors are swallowed to "no local files" so playback falls back.
func (s *Service) ReleasesForSearch(ctx context.Context, req core.SearchRequest) []core.Release {
	if s == nil || req.ReleaseAliasesOnly || ctx.Err() != nil {
		return nil
	}
	id, season, episode, ok := identityForSearch(req)
	if !ok {
		return nil
	}
	rels, loaded := s.releasePageMatch(ctx, id, season, episode)
	if loaded {
		rels = slices.Clone(rels)
	} else {
		var err error
		rels, err = s.LocalReleases(ctx, id, season, episode)
		if err != nil {
			s.log.DebugContext(ctx, "local releases lookup failed", "err", err)
			return nil
		}
	}
	// Arr local releases carry the catalogue title/year; do the same so the
	// resolver's title checks see the title it asked for.
	for i := range rels {
		rels[i].Info.Title, rels[i].Info.Year = req.Title, req.Year
		rels[i].TitleIDs = req.IDs
	}
	return rels
}

// HasLocalFileForSearch is the SearchRequest presence adapter.
func (s *Service) HasLocalFileForSearch(ctx context.Context, req core.SearchRequest) bool {
	if s == nil || req.ReleaseAliasesOnly || ctx.Err() != nil {
		return false
	}
	id, season, episode, ok := identityForSearch(req)
	if !ok {
		return false
	}
	if rels, loaded := s.releasePageMatch(ctx, id, season, episode); loaded {
		return len(rels) > 0
	}
	return s.HasLocalFile(ctx, id, season, episode)
}

// AbsolutePath returns the resolved path for a permitted, available file.
func (s *Service) AbsolutePath(ctx context.Context, fileID int64) (string, Root, File, error) {
	full, root, f, err := s.libraryFilePath(ctx, fileID)
	if err != nil {
		return "", root, f, err
	}
	resolved, err := s.linkResolver(ctx, root).Resolve(full)
	return resolved, root, f, err
}

// libraryFilePath validates access and returns the file's name in its library.
func (s *Service) libraryFilePath(ctx context.Context, fileID int64) (string, Root, File, error) {
	f, err := s.GetFile(ctx, fileID)
	if err != nil {
		return "", Root{}, File{}, err
	}
	root, err := s.GetRoot(ctx, f.RootID)
	if err != nil {
		return "", Root{}, File{}, err
	}
	matchKind := ""
	if f.MatchState == StateMatched && (f.MatchKind == "movie" || f.MatchKind == "episode") {
		matchKind = f.MatchKind
	}
	if allowed, restricted := s.effectiveAllowedLibraries(ctx, matchKind); restricted && !slices.Contains(allowed, root.LibraryID) {
		return "", Root{}, File{}, ErrNotFound
	}
	if !root.Online || !f.MissingSince.IsZero() {
		return "", root, f, ErrRootOffline
	}
	onDisk := f.DiskRelPath
	if onDisk == "" {
		onDisk = f.RelPath
	}
	onDisk, err = validateDiskRelPath(onDisk)
	if err != nil {
		return "", root, f, err
	}
	full := filepath.Join(root.Path, filepath.FromSlash(onDisk))
	return full, root, f, nil
}

// OpenFile opens a matched or personal local video/disc file by id for
// playback. Opening is confined to library folders and approved mounts.
// Use OpenSTRM at prepare time to resolve .strm links.
func (s *Service) OpenFile(ctx context.Context, fileID int64) (*os.File, error) {
	return s.openRootRegularFile(ctx, fileID, func(k Kind) bool {
		return k == KindVideo || k == KindDisc
	})
}

// OpenSTRM opens a matched or personal .strm link file by id for prepare-time
// URL resolution, enforcing viewer permissions, online root status, and
// symlink containment within library folders and approved mounts.
func (s *Service) OpenSTRM(ctx context.Context, fileID int64) (*os.File, error) {
	return s.openRootRegularFile(ctx, fileID, func(k Kind) bool {
		return k == KindStrm
	})
}

func (s *Service) openRootRegularFile(ctx context.Context, fileID int64, allowKind func(Kind) bool) (*os.File, error) {
	full, root, f, err := s.libraryFilePath(ctx, fileID)
	if err != nil {
		return nil, err
	}
	if f.Unreadable || !allowKind(f.Kind) ||
		(f.MatchState != StateMatched && f.MatchState != StatePersonal) {
		return nil, core.ErrNotAvailable
	}
	of, err := s.fileOpener(ctx, root)(full)
	if err != nil {
		return nil, core.ErrNotAvailable
	}
	fi, err := of.Stat()
	if err != nil || !fi.Mode().IsRegular() || fi.Size() <= 0 {
		_ = of.Close()
		return nil, core.ErrNotAvailable
	}
	return of, nil
}

// OpenGUID opens the video/disc file named by a "local-file:<id>" GUID.
func (s *Service) OpenGUID(ctx context.Context, guid string) (*os.File, error) {
	id, ok := ParseGUID(guid)
	if !ok {
		return nil, core.ErrNotAvailable
	}
	return s.OpenFile(ctx, id)
}

// OpenSTRMGUID opens the .strm link file named by a "local-file:<id>" GUID.
func (s *Service) OpenSTRMGUID(ctx context.Context, guid string) (*os.File, error) {
	id, ok := ParseGUID(guid)
	if !ok {
		return nil, core.ErrNotAvailable
	}
	return s.OpenSTRM(ctx, id)
}

// SetProbe stores wave 2's probe JSON for a file.
func (s *Service) SetProbe(ctx context.Context, fileID int64, probe json.RawMessage) error {
	_, err := s.db.ExecContext(ctx, `UPDATE local_files SET probe=?, personal_runtime=?, updated_at=? WHERE id=?`,
		string(probe), int64(probeDuration(string(probe))), s.now().Unix(), fileID)
	return err
}

// --- Needs a look ---

// NeedsLook returns the queue, newest first, capped by limit (owner API).
func (s *Service) NeedsLook(ctx context.Context, libraryID core.LibraryID, limit int) ([]NeedsLookItem, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	q := `SELECT f.id, f.root_id, f.relpath, f.size, f.match_kind, f.match_source, f.confidence
		FROM local_files f JOIN local_roots r ON r.id=f.root_id
		WHERE f.match_state='needs_look'`
	var args []any
	if libraryID != 0 {
		q += ` AND r.library_id=?`
		args = append(args, int64(libraryID))
	}
	q += ` ORDER BY f.updated_at DESC, f.id LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []NeedsLookItem
	for rows.Next() {
		var it NeedsLookItem
		if err := rows.Scan(&it.FileID, &it.RootID, &it.RelPath, &it.Size, &it.MatchKind, &it.Source, &it.Confidence); err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		cands, err := s.candidatesOf(ctx, out[i].FileID)
		if err != nil {
			return nil, err
		}
		out[i].Candidates = cands
	}
	return out, nil
}

func (s *Service) candidatesOf(ctx context.Context, fileID int64) ([]Candidate, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT tmdb, imdb, tvdb, anidb, title, year, kind, score
		FROM local_candidates WHERE file_id=? ORDER BY rank`, fileID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []Candidate{}
	for rows.Next() {
		var c Candidate
		if err := rows.Scan(&c.TMDB, &c.IMDB, &c.TVDB, &c.AniDB, &c.Title, &c.Year, &c.Kind, &c.Score); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// ManualMatch is an owner's own answer for a file: a candidate, bare IDs, or
// "personal"/"ignored". It sticks to the file row across moves.
type ManualMatch struct {
	Candidate *Candidate // pick one of the stored candidates' identities
	Kind      string     // "movie", "episode", "extra", "personal", "ignored"
	Season    int
	Episodes  []int
	Edition   string
}

// ResolveNeedsLook applies an owner's answer to one file.
func (s *Service) ResolveNeedsLook(ctx context.Context, fileID int64, m ManualMatch) error {
	f, err := s.GetFile(ctx, fileID)
	if err != nil {
		return err
	}
	root, err := s.GetRoot(ctx, f.RootID)
	if err != nil {
		return err
	}
	now := s.now().Unix()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var newKey core.RatingKey
	switch m.Kind {
	case "ignored":
		if _, err := tx.ExecContext(ctx, `UPDATE local_files SET match_state='ignored', match_source='manual',
			confidence=0, match_kind='', title_key=0, tmdb=0, imdb='', tvdb=0, anidb=0, season=-1,
			edition='', version_group='', extra_type='', extra_of='', manual=1, updated_at=? WHERE id=?`,
			now, fileID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM local_file_episodes WHERE file_id=?`, fileID); err != nil {
			return err
		}
		if err := s.deletePersonalTx(ctx, tx, root.LibraryID, fileID); err != nil {
			return err
		}
	case "personal":
		if _, err := tx.ExecContext(ctx, `UPDATE local_files SET match_state='personal', match_source='manual',
			confidence=0, match_kind='personal', title_key=0, tmdb=0, imdb='', tvdb=0, anidb=0, season=-1,
			edition='', version_group='', extra_type='', extra_of='', manual=1, updated_at=? WHERE id=?`,
			now, fileID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM local_file_episodes WHERE file_id=?`, fileID); err != nil {
			return err
		}
		if err := s.upsertPersonalTx(ctx, tx, root.LibraryID, fileID, timeNano(f.ModTime), personalChain(f.RelPath), personalTitle(f.RelPath)); err != nil {
			return err
		}
	case "movie", "episode", "extra":
		if m.Candidate == nil || (m.Candidate.TMDB == 0 && m.Candidate.IMDB == "" && m.Candidate.TVDB == 0 && m.Candidate.AniDB == 0) {
			return fmt.Errorf("%w: a manual match needs a title id", ErrInvalid)
		}
		c := *m.Candidate
		newKey = titleKeyFor(c, m.Kind)
		season := -1
		if m.Kind != "movie" {
			season = m.Season
		}
		if _, err := tx.ExecContext(ctx, `UPDATE local_files SET match_state='matched', match_source='manual',
			confidence=1, match_kind=?, title_key=?, tmdb=?, imdb=?, tvdb=?, anidb=?, season=?, edition=?, manual=1, updated_at=? WHERE id=?`,
			m.Kind, int64(newKey), c.TMDB, c.IMDB, c.TVDB, c.AniDB, season, m.Edition, now, fileID); err != nil {
			return err
		}
		if err := s.deletePersonalTx(ctx, tx, root.LibraryID, fileID); err != nil {
			return err
		}
		epProp := Proposal{Season: m.Season}
		if m.Kind != "movie" {
			epProp.Episodes = m.Episodes
		}
		if err := s.replaceEpisodesTx(ctx, tx, fileID, epProp); err != nil {
			return err
		}
		if err := s.addMembershipTx(ctx, tx, root.LibraryID, newKey); err != nil {
			return err
		}
	default:
		return fmt.Errorf("%w: unknown match kind %q", ErrInvalid, m.Kind)
	}
	if f.TitleKey != 0 && f.TitleKey != newKey {
		if err := s.dropMembershipIfLastTx(ctx, tx, root.LibraryID, f.TitleKey, fileID); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if f.TitleKey != 0 || newKey != 0 {
		s.notifyMembershipChanged(root.LibraryID)
	}
	return s.refreshCounts(ctx, f.RootID)
}

// Unmatch clears a file's match back to unmatched (owner undo), including a
// manual match.
func (s *Service) Unmatch(ctx context.Context, fileID int64) error {
	f, err := s.GetFile(ctx, fileID)
	if err != nil {
		return err
	}
	root, err := s.GetRoot(ctx, f.RootID)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := s.clearMatchTx(ctx, tx, f, root.LibraryID); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if f.TitleKey != 0 {
		s.notifyMembershipChanged(root.LibraryID)
	}
	return s.refreshCounts(ctx, f.RootID)
}

// --- Personal items ---

// ListPersonal lists personal items for a library, folder by folder then
// by title. Wave 1's minimal list API: folder chain is returned whole so
// wave 2 can render the tree. The order lives on local_personal alone
// (local_personal_browse), so a page is an index walk of one page's rows
// at any library size; ordering by the file's relpath instead would sort
// every personal row to render page one.
func (s *Service) ListPersonal(ctx context.Context, libraryID core.LibraryID, limit, offset int) ([]PersonalItem, error) {
	if limit <= 0 || limit > 1000 {
		limit = 200
	}
	if offset < 0 {
		offset = 0
	}
	q := `SELECT f.id, f.root_id, p.library_id, p.parent_path, f.relpath, p.folder_chain, p.title, f.size, f.mtime, f.probe, COALESCE(pf.id, 0)
		FROM local_personal p
		JOIN local_files f ON f.id=p.file_id
		LEFT JOIN local_personal_folders pf ON pf.library_id=p.library_id AND pf.path=p.parent_path
		WHERE 1=1`
	var args []any
	if libraryID != 0 {
		q += ` AND p.library_id=?`
		args = append(args, int64(libraryID))
	}
	allowed, restricted := core.CatalogViewerAllowedLibraries(ctx)
	if restricted {
		if len(allowed) == 0 || (libraryID != 0 && !slices.Contains(allowed, libraryID)) {
			return nil, nil
		}
		if libraryID == 0 {
			q += ` AND p.library_id IN (` + personalPlaceholders(len(allowed)) + `)`
			for _, id := range allowed {
				args = append(args, int64(id))
			}
		}
	}
	if offset >= personalRankSpan || (libraryID == 0 && restricted) {
		return s.rankConsolePersonal(ctx, libraryID, allowed, limit, offset)
	}
	q += ` ORDER BY p.folder_chain, p.title, p.file_id LIMIT ? OFFSET ?`
	args = append(args, limit, offset)
	return queryPersonalItems(ctx, s.db, q, args...)
}
