package localmedia

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/releaseparse"
)

// GUIDPrefix namespaces native local-file releases: "local-file:<file id>".
const GUIDPrefix = "local-file:"

func GUIDFor(fileID int64) string { return GUIDPrefix + strconv.FormatInt(fileID, 10) }

// ParseGUID extracts the file id from a local-file GUID.
func ParseGUID(guid string) (int64, bool) {
	rest, ok := strings.CutPrefix(guid, GUIDPrefix)
	if !ok {
		return 0, false
	}
	id, err := strconv.ParseInt(rest, 10, 64)
	return id, err == nil && id > 0
}

// LocalReleases offers the matched local files for one title as releases on
// the catalogue title (spec item 2). One indexed query; season<0 asks for a
// movie, otherwise the file must carry that season/episode. Files on an
// offline root, or marked missing, are not offered, so playback falls back
// to streaming without anyone noticing. Quality and HDR facts come from
// the file name until probe data exists (wave 2).
func (s *Service) LocalReleases(ctx context.Context, id TitleIdentity, season, episode int) ([]core.Release, error) {
	if id.Key == 0 && id.TMDB == 0 && id.IMDB == "" && id.TVDB == 0 && id.AniDB == 0 {
		return nil, nil
	}
	q := `SELECT f.id, f.relpath, f.size, f.mtime, f.match_kind, f.season, f.edition
		FROM local_files f JOIN local_roots r ON r.id=f.root_id
		WHERE r.online<>0 AND f.match_state='matched' AND f.missing_since=0 AND f.size>0
		AND (f.title_key=? OR (?<>0 AND f.tmdb=?) OR (?<>'' AND f.imdb=?) OR (?<>0 AND f.tvdb=?) OR (?<>0 AND f.anidb=?))`
	args := []any{int64(id.Key), id.TMDB, id.TMDB, id.IMDB, id.IMDB, id.TVDB, id.TVDB, id.AniDB, id.AniDB}
	if season < 0 {
		q += ` AND f.match_kind='movie'`
	} else {
		q += ` AND f.match_kind='episode' AND EXISTS (SELECT 1 FROM local_file_episodes e
			WHERE e.file_id=f.id AND e.season=? AND e.episode=?)`
		args = append(args, season, episode)
	}
	q += ` ORDER BY f.size DESC`
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	type hit struct {
		fileID, size, mt   int64
		rel, kind, edition string
		season             int
	}
	var hits []hit
	for rows.Next() {
		var h hit
		if err := rows.Scan(&h.fileID, &h.rel, &h.size, &h.mt, &h.kind, &h.season, &h.edition); err != nil {
			return nil, err
		}
		hits = append(hits, h)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	_ = rows.Close()
	var out []core.Release
	for _, h := range hits {
		fileID, size, mt, rel, matchKind, fSeason, edition := h.fileID, h.size, h.mt, h.rel, h.kind, h.season, h.edition
		name := path.Base(rel)
		info := releaseparse.Parse(name)
		if edition != "" {
			info.Edition = edition
		}
		category := 2000
		if matchKind == "episode" {
			category = 5000
			info.Seasons = []int{fSeason}
			if eps, err := s.fileEpisodes(ctx, fileID); err == nil {
				for _, e := range eps {
					if e.Season == fSeason {
						info.Episodes = append(info.Episodes, e.Episode)
					}
				}
			}
			if len(info.Episodes) == 0 && episode > 0 {
				info.Episodes = []int{episode}
			}
			info.FullSeason, info.AirDate = false, ""
		}
		guid := GUIDFor(fileID)
		out = append(out, core.Release{
			ID:   fmt.Sprintf("local:%x", sha256.Sum256([]byte(guid))),
			GUID: guid, Name: name, Indexer: "Local files", Protocol: "direct",
			Size: size, Info: info, Category: category,
			TitleIDs: core.IDs{TMDB: id.TMDB, IMDB: id.IMDB, TVDB: id.TVDB}, TitleIDsEchoed: true,
			PubDate: unixOrZero(mt), Grabs: 1_000_000,
		})
	}
	return out, rows.Err()
}

// HasLocalFile is the presence check: one indexed EXISTS, no filesystem I/O.
func (s *Service) HasLocalFile(ctx context.Context, id TitleIdentity, season, episode int) bool {
	if id.Key == 0 && id.TMDB == 0 && id.IMDB == "" && id.TVDB == 0 && id.AniDB == 0 {
		return false
	}
	q := `SELECT 1 FROM local_files f JOIN local_roots r ON r.id=f.root_id
		WHERE r.online<>0 AND f.match_state='matched' AND f.missing_since=0 AND f.size>0
		AND (f.title_key=? OR (?<>0 AND f.tmdb=?) OR (?<>'' AND f.imdb=?) OR (?<>0 AND f.tvdb=?) OR (?<>0 AND f.anidb=?))`
	args := []any{int64(id.Key), id.TMDB, id.TMDB, id.IMDB, id.IMDB, id.TVDB, id.TVDB, id.AniDB, id.AniDB}
	if season < 0 {
		q += ` AND f.match_kind='movie'`
	} else {
		q += ` AND f.match_kind='episode' AND EXISTS (SELECT 1 FROM local_file_episodes e
			WHERE e.file_id=f.id AND e.season=? AND e.episode=?)`
		args = append(args, season, episode)
	}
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
	rels, err := s.LocalReleases(ctx, id, season, episode)
	if err != nil {
		s.log.DebugContext(ctx, "local releases lookup failed", "err", err)
		return nil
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
	return ok && s.HasLocalFile(ctx, id, season, episode)
}

// AbsolutePath resolves a file id to the path Ether sees: the root path as
// entered, joined with the stored relative path. The relative path was
// validated on write, so it cannot escape the root lexically; a symlink
// inside the root may still point outside, which is allowed (spec item 7).
func (s *Service) AbsolutePath(ctx context.Context, fileID int64) (string, Root, File, error) {
	f, err := s.GetFile(ctx, fileID)
	if err != nil {
		return "", Root{}, File{}, err
	}
	root, err := s.GetRoot(ctx, f.RootID)
	if err != nil {
		return "", Root{}, File{}, err
	}
	if !root.Online || !f.MissingSince.IsZero() {
		return "", root, f, ErrRootOffline
	}
	onDisk := f.DiskRelPath
	if onDisk == "" {
		onDisk = f.RelPath
	}
	full := filepath.Join(root.Path, filepath.FromSlash(onDisk))
	return full, root, f, nil
}

// OpenFile opens a local file by id for playback (regular files only).
func (s *Service) OpenFile(ctx context.Context, fileID int64) (*os.File, error) {
	full, _, _, err := s.AbsolutePath(ctx, fileID)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(full) //nolint:gosec // path is an owner-configured root + validated relpath
	if err != nil {
		return nil, core.ErrNotAvailable
	}
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		_ = f.Close()
		return nil, core.ErrNotAvailable
	}
	return f, nil
}

// OpenGUID opens the file named by a "local-file:<id>" GUID.
func (s *Service) OpenGUID(ctx context.Context, guid string) (*os.File, error) {
	id, ok := ParseGUID(guid)
	if !ok {
		return nil, core.ErrNotAvailable
	}
	return s.OpenFile(ctx, id)
}

// SetProbe stores wave 2's probe JSON for a file.
func (s *Service) SetProbe(ctx context.Context, fileID int64, probe json.RawMessage) error {
	_, err := s.db.ExecContext(ctx, `UPDATE local_files SET probe=?, updated_at=? WHERE id=?`,
		string(probe), s.now().Unix(), fileID)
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
	switch m.Kind {
	case "ignored":
		if _, err := tx.ExecContext(ctx, `UPDATE local_files SET match_state='ignored', manual=1, updated_at=? WHERE id=?`, now, fileID); err != nil {
			return err
		}
	case "personal":
		chain, _ := json.Marshal(personalChain(f.RelPath))
		if _, err := tx.ExecContext(ctx, `UPDATE local_files SET match_state='personal', match_kind='personal', manual=1, title_key=0, updated_at=? WHERE id=?`, now, fileID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO local_personal(file_id, folder_chain, title) VALUES(?,?,?)
			ON CONFLICT(file_id) DO UPDATE SET folder_chain=excluded.folder_chain, title=excluded.title`,
			fileID, string(chain), personalTitle(f.RelPath)); err != nil {
			return err
		}
	case "movie", "episode", "extra":
		if m.Candidate == nil || (m.Candidate.TMDB == 0 && m.Candidate.IMDB == "" && m.Candidate.TVDB == 0 && m.Candidate.AniDB == 0) {
			return fmt.Errorf("%w: a manual match needs a title id", ErrInvalid)
		}
		c := *m.Candidate
		key := titleKeyFor(c, m.Kind)
		season := -1
		if m.Kind != "movie" {
			season = m.Season
		}
		if _, err := tx.ExecContext(ctx, `UPDATE local_files SET match_state='matched', match_source='manual',
			confidence=1, match_kind=?, title_key=?, tmdb=?, imdb=?, tvdb=?, anidb=?, season=?, edition=?, manual=1, updated_at=? WHERE id=?`,
			m.Kind, int64(key), c.TMDB, c.IMDB, c.TVDB, c.AniDB, season, m.Edition, now, fileID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM local_personal WHERE file_id=?`, fileID); err != nil {
			return err
		}
		if err := s.replaceEpisodesTx(ctx, tx, fileID, Proposal{Season: m.Season, Episodes: m.Episodes}); err != nil {
			return err
		}
		if err := s.addMembershipTx(ctx, tx, root.LibraryID, key); err != nil {
			return err
		}
	default:
		return fmt.Errorf("%w: unknown match kind %q", ErrInvalid, m.Kind)
	}
	if f.TitleKey != 0 {
		if err := s.dropMembershipIfLastTx(ctx, tx, root.LibraryID, f.TitleKey, fileID); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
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
	return s.refreshCounts(ctx, f.RootID)
}

// --- Personal items ---

// ListPersonal lists personal items for a library, optionally under one
// folder-chain prefix (slash-joined). Wave 1's minimal list API: folder
// chain is returned whole so wave 2 can render the tree.
func (s *Service) ListPersonal(ctx context.Context, libraryID core.LibraryID, limit, offset int) ([]PersonalItem, error) {
	if limit <= 0 || limit > 1000 {
		limit = 200
	}
	if offset < 0 {
		offset = 0
	}
	rows, err := s.db.QueryContext(ctx, `SELECT f.id, f.root_id, r.library_id, f.relpath, p.folder_chain, p.title, f.size, f.mtime
		FROM local_personal p JOIN local_files f ON f.id=p.file_id JOIN local_roots r ON r.id=f.root_id
		WHERE f.match_state='personal' AND (?=0 OR r.library_id=?)
		ORDER BY p.folder_chain, f.relpath LIMIT ? OFFSET ?`,
		int64(libraryID), int64(libraryID), limit, offset)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []PersonalItem
	for rows.Next() {
		var it PersonalItem
		var chain string
		var libID, mt int64
		if err := rows.Scan(&it.FileID, &it.RootID, &libID, &it.RelPath, &chain, &it.Title, &it.Size, &mt); err != nil {
			return nil, err
		}
		it.LibraryID = core.LibraryID(libID)
		_ = json.Unmarshal([]byte(chain), &it.FolderChain)
		it.ModTime = unixOrZero(mt)
		out = append(out, it)
	}
	return out, rows.Err()
}
