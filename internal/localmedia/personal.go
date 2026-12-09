package localmedia

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/releaseparse"
)

func libraryAllowed(ctx context.Context, libraryID core.LibraryID) bool {
	if libraryID <= 0 {
		return false
	}
	allowed, restricted := core.CatalogViewerAllowedLibraries(ctx)
	if !restricted {
		return true
	}
	return slices.Contains(allowed, libraryID)
}

func normalizePersonalChain(chain []string) ([]string, string) {
	if len(chain) == 0 {
		return []string{}, ""
	}
	clean := make([]string, 0, len(chain))
	for _, raw := range chain {
		for _, seg := range strings.Split(strings.ReplaceAll(strings.TrimSpace(raw), `\`, "/"), "/") {
			seg = strings.TrimSpace(seg)
			if seg == "" || seg == "." || seg == ".." {
				continue
			}
			if normSeg, err := NormalizeRelPath(seg); err == nil {
				clean = append(clean, normSeg)
			}
		}
	}
	if len(clean) == 0 {
		return []string{}, ""
	}
	return clean, strings.Join(clean, "/")
}

func (s *Service) ensurePersonalFolderChainTx(ctx context.Context, tx *sql.Tx, libraryID core.LibraryID, chain []string) error {
	for i := range chain {
		folderPath := strings.Join(chain[:i+1], "/")
		folderParent := strings.Join(chain[:i], "/")
		folderName := chain[i]
		var existingID int64
		err := tx.QueryRowContext(ctx,
			`SELECT id FROM local_personal_folders WHERE library_id=? AND path=?`,
			int64(libraryID), folderPath).Scan(&existingID)
		if err == nil {
			continue
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		folderID, err := nextSeq(ctx, tx, 3)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO local_personal_folders(id, library_id, path, parent_path, name)
			VALUES(?, ?, ?, ?, ?) ON CONFLICT(library_id, path) DO NOTHING`,
			folderID, int64(libraryID), folderPath, folderParent, folderName); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) upsertPersonalTx(ctx context.Context, tx *sql.Tx, libraryID core.LibraryID, fileID, mtimeNano int64, chain []string, title string) error {
	cleanChain, parentPath := normalizePersonalChain(chain)
	var oldParent string
	hadOld := false
	if err := tx.QueryRowContext(ctx, `SELECT parent_path FROM local_personal WHERE file_id=?`, fileID).Scan(&oldParent); err == nil {
		hadOld = true
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if err := s.ensurePersonalFolderChainTx(ctx, tx, libraryID, cleanChain); err != nil {
		return err
	}
	chainJSON, _ := json.Marshal(cleanChain)
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO local_personal(file_id, library_id, parent_path, mtime, folder_chain, title)
		VALUES(?, ?, ?, ?, ?, ?)
		ON CONFLICT(file_id) DO UPDATE SET
			library_id=excluded.library_id,
			parent_path=excluded.parent_path,
			mtime=excluded.mtime,
			folder_chain=excluded.folder_chain,
			title=excluded.title`,
		fileID, int64(libraryID), parentPath, mtimeNano, string(chainJSON), title); err != nil {
		return err
	}
	if hadOld && oldParent != "" && oldParent != parentPath {
		return s.prunePersonalFolderChainTx(ctx, tx, libraryID, oldParent)
	}
	return nil
}

func (s *Service) deletePersonalTx(ctx context.Context, tx *sql.Tx, libraryID core.LibraryID, fileID int64) error {
	var oldParent string
	var oldLib int64
	err := tx.QueryRowContext(ctx, `SELECT library_id, parent_path FROM local_personal WHERE file_id=?`, fileID).Scan(&oldLib, &oldParent)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM local_personal WHERE file_id=?`, fileID); err != nil {
		return err
	}
	targetLib := libraryID
	if targetLib == 0 && oldLib > 0 {
		targetLib = core.LibraryID(oldLib)
	}
	if targetLib > 0 && oldParent != "" {
		return s.prunePersonalFolderChainTx(ctx, tx, targetLib, oldParent)
	}
	return nil
}

func (s *Service) prunePersonalFolderChainTx(ctx context.Context, tx *sql.Tx, libraryID core.LibraryID, startPath string) error {
	for cur := startPath; cur != ""; cur = dirOf(cur) {
		var one int
		err := tx.QueryRowContext(ctx,
			`SELECT 1 FROM local_personal WHERE library_id=? AND parent_path=? LIMIT 1`,
			int64(libraryID), cur).Scan(&one)
		if err == nil {
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		err = tx.QueryRowContext(ctx,
			`SELECT 1 FROM local_personal_folders WHERE library_id=? AND parent_path=? LIMIT 1`,
			int64(libraryID), cur).Scan(&one)
		if err == nil {
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM local_personal_folders WHERE library_id=? AND path=?`,
			int64(libraryID), cur); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) prunePersonalFoldersTx(ctx context.Context, tx *sql.Tx, libraryID core.LibraryID) error {
	rows, err := tx.QueryContext(ctx,
		`SELECT path FROM local_personal_folders WHERE library_id=? ORDER BY length(path) DESC, path DESC`,
		int64(libraryID))
	if err != nil {
		return err
	}
	var paths []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			_ = rows.Close()
			return err
		}
		paths = append(paths, p)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	_ = rows.Close()
	for _, p := range paths {
		var one int
		if err := tx.QueryRowContext(ctx,
			`SELECT 1 FROM local_personal WHERE library_id=? AND parent_path=? LIMIT 1`,
			int64(libraryID), p).Scan(&one); err == nil {
			continue
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err := tx.QueryRowContext(ctx,
			`SELECT 1 FROM local_personal_folders WHERE library_id=? AND parent_path=? LIMIT 1`,
			int64(libraryID), p).Scan(&one); err == nil {
			continue
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM local_personal_folders WHERE library_id=? AND path=?`,
			int64(libraryID), p); err != nil {
			return err
		}
	}
	return nil
}

func normalizePersonalPageBounds(limit, offset int) (int, int) {
	if limit <= 0 {
		limit = 200
	}
	if limit > 5000 {
		limit = 5000
	}
	if offset < 0 {
		offset = 0
	}
	return limit, offset
}

func probeDuration(raw string) time.Duration {
	if p, ok := ParseProbe(raw); ok && p.Info.Duration > 0 {
		return p.Info.Duration
	}
	return 0
}

// HasPersonalItems reports whether libraryID currently holds any personal video
// items visible to ctx's viewer. One indexed probe.
func (s *Service) HasPersonalItems(ctx context.Context, libraryID core.LibraryID) (bool, error) {
	if s == nil || !libraryAllowed(ctx, libraryID) {
		return false, nil
	}
	var one int
	err := s.db.QueryRowContext(ctx,
		`SELECT 1 FROM local_personal WHERE library_id=? LIMIT 1`, int64(libraryID)).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil && one == 1, err
}

// CountPersonalItems counts the personal video leaves of libraryID visible to
// ctx's viewer.
func (s *Service) CountPersonalItems(ctx context.Context, libraryID core.LibraryID) (int, error) {
	if s == nil || !libraryAllowed(ctx, libraryID) {
		return 0, nil
	}
	var total int
	err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM local_personal WHERE library_id=?`, int64(libraryID)).Scan(&total)
	return total, err
}

func (s *Service) populateFolderCountsAndParent(ctx context.Context, f *PersonalFolder) error {
	if f.ParentPath != "" && f.ParentID == 0 {
		var pid int64
		if err := s.db.QueryRowContext(ctx,
			`SELECT id FROM local_personal_folders WHERE library_id=? AND path=?`,
			int64(f.LibraryID), f.ParentPath).Scan(&pid); err == nil {
			f.ParentID = pid
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
	}
	var subFolders, subItems int
	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM local_personal_folders WHERE library_id=? AND parent_path=?`,
		int64(f.LibraryID), f.Path).Scan(&subFolders); err != nil {
		return err
	}
	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM local_personal WHERE library_id=? AND parent_path=?`,
		int64(f.LibraryID), f.Path).Scan(&subItems); err != nil {
		return err
	}
	f.ChildCount = subFolders + subItems
	return nil
}

// GetPersonalFolder returns one personal folder node by ID, enforcing viewer
// library restrictions.
func (s *Service) GetPersonalFolder(ctx context.Context, folderID int64) (PersonalFolder, error) {
	if s == nil || folderID <= 0 {
		return PersonalFolder{}, ErrNotFound
	}
	var f PersonalFolder
	var libID int64
	err := s.db.QueryRowContext(ctx,
		`SELECT id, library_id, path, parent_path, name FROM local_personal_folders WHERE id=?`,
		folderID).Scan(&f.ID, &libID, &f.Path, &f.ParentPath, &f.Name)
	if errors.Is(err, sql.ErrNoRows) {
		return PersonalFolder{}, ErrNotFound
	}
	if err != nil {
		return PersonalFolder{}, err
	}
	f.LibraryID = core.LibraryID(libID)
	if !libraryAllowed(ctx, f.LibraryID) {
		return PersonalFolder{}, ErrNotFound
	}
	if err := s.populateFolderCountsAndParent(ctx, &f); err != nil {
		return PersonalFolder{}, err
	}
	return f, nil
}

// GetPersonalFolderByPath returns one personal folder node by library and
// relative folder path.
func (s *Service) GetPersonalFolderByPath(ctx context.Context, libraryID core.LibraryID, folderPath string) (PersonalFolder, error) {
	if s == nil || !libraryAllowed(ctx, libraryID) {
		return PersonalFolder{}, ErrNotFound
	}
	normPath, err := normalizeDirPrefix(folderPath)
	if err != nil || normPath == "" {
		return PersonalFolder{}, ErrNotFound
	}
	var f PersonalFolder
	var libID int64
	err = s.db.QueryRowContext(ctx,
		`SELECT id, library_id, path, parent_path, name FROM local_personal_folders WHERE library_id=? AND path=?`,
		int64(libraryID), normPath).Scan(&f.ID, &libID, &f.Path, &f.ParentPath, &f.Name)
	if errors.Is(err, sql.ErrNoRows) {
		return PersonalFolder{}, ErrNotFound
	}
	if err != nil {
		return PersonalFolder{}, err
	}
	f.LibraryID = core.LibraryID(libID)
	if err := s.populateFolderCountsAndParent(ctx, &f); err != nil {
		return PersonalFolder{}, err
	}
	return f, nil
}

// GetPersonalItem reads one personal video item and its underlying File row by
// file ID, enforcing viewer library permissions.
func (s *Service) GetPersonalItem(ctx context.Context, fileID int64) (PersonalItem, File, error) {
	if s == nil || fileID <= 0 {
		return PersonalItem{}, File{}, ErrNotFound
	}
	f, err := s.GetFile(ctx, fileID)
	if err != nil {
		return PersonalItem{}, File{}, err
	}
	if f.MatchState != StatePersonal {
		return PersonalItem{}, File{}, ErrNotFound
	}
	var it PersonalItem
	var libID, mt int64
	var parentFolderID sql.NullInt64
	var chain string
	err = s.db.QueryRowContext(ctx,
		`SELECT p.library_id, p.parent_path, p.folder_chain, p.title, p.mtime, pf.id
		FROM local_personal p
		LEFT JOIN local_personal_folders pf ON pf.library_id=p.library_id AND pf.path=p.parent_path
		WHERE p.file_id=?`,
		fileID).Scan(&libID, &it.ParentPath, &chain, &it.Title, &mt, &parentFolderID)
	if errors.Is(err, sql.ErrNoRows) {
		return PersonalItem{}, File{}, ErrNotFound
	}
	if err != nil {
		return PersonalItem{}, File{}, err
	}
	if libID == 0 {
		root, rerr := s.GetRoot(ctx, f.RootID)
		if rerr != nil {
			return PersonalItem{}, File{}, rerr
		}
		libID = int64(root.LibraryID)
	}
	it.LibraryID = core.LibraryID(libID)
	if !libraryAllowed(ctx, it.LibraryID) {
		return PersonalItem{}, File{}, ErrNotFound
	}
	it.FileID = f.ID
	it.RootID = f.RootID
	it.ParentFolderID = parentFolderID.Int64
	it.RelPath = f.RelPath
	it.Size = f.Size
	it.ModTime = nanoOrZero(mt)
	if it.ModTime.IsZero() {
		it.ModTime = f.ModTime
	}
	_ = json.Unmarshal([]byte(chain), &it.FolderChain)
	it.Duration = probeDuration(f.Probe)
	return it, f, nil
}

// ListPersonalDirectory returns one SQL-paged directory level of personal
// subfolders and video items under parentPath ("" for the library's root level).
// Both counts and row slices use covering index scans on
// local_personal_folders_parent and local_personal_parent, so a 10,000-file
// folder never loads unbounded rows into memory.
func (s *Service) ListPersonalDirectory(ctx context.Context, libraryID core.LibraryID, parentPath string, limit, offset int) (PersonalDirectoryPage, error) {
	return s.ListPersonalDirectoryFiltered(ctx, libraryID, parentPath, true, true, false, limit, offset)
}

// ListPersonalDirectoryFiltered pages one directory level of personal folders
// and/or video items under parentPath in SQL.
func (s *Service) ListPersonalDirectoryFiltered(ctx context.Context, libraryID core.LibraryID, parentPath string, includeFolders, includeItems, sortByMtimeDesc bool, limit, offset int) (PersonalDirectoryPage, error) {
	if s == nil || !libraryAllowed(ctx, libraryID) || (!includeFolders && !includeItems) {
		return PersonalDirectoryPage{}, nil
	}
	normParent, err := normalizeDirPrefix(parentPath)
	if err != nil {
		return PersonalDirectoryPage{}, err
	}
	limit, offset = normalizePersonalPageBounds(limit, offset)

	var parentFolderID int64
	if normParent != "" {
		err := s.db.QueryRowContext(ctx,
			`SELECT id FROM local_personal_folders WHERE library_id=? AND path=?`,
			int64(libraryID), normParent).Scan(&parentFolderID)
		if errors.Is(err, sql.ErrNoRows) {
			return PersonalDirectoryPage{}, ErrNotFound
		}
		if err != nil {
			return PersonalDirectoryPage{}, err
		}
	}

	var page PersonalDirectoryPage
	if includeFolders {
		if err := s.db.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM local_personal_folders WHERE library_id=? AND parent_path=?`,
			int64(libraryID), normParent).Scan(&page.FolderTotal); err != nil {
			return PersonalDirectoryPage{}, err
		}
	}
	if includeItems {
		if err := s.db.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM local_personal WHERE library_id=? AND parent_path=?`,
			int64(libraryID), normParent).Scan(&page.ItemTotal); err != nil {
			return PersonalDirectoryPage{}, err
		}
	}
	page.Total = page.FolderTotal + page.ItemTotal
	if offset >= page.Total {
		return page, nil
	}

	rem := limit
	if includeFolders && offset < page.FolderTotal {
		frows, err := s.db.QueryContext(ctx,
			`SELECT f.id, f.path, f.parent_path, f.name,
				(SELECT COUNT(*) FROM local_personal_folders c WHERE c.library_id=f.library_id AND c.parent_path=f.path) +
				(SELECT COUNT(*) FROM local_personal p WHERE p.library_id=f.library_id AND p.parent_path=f.path)
			FROM local_personal_folders f
			WHERE f.library_id=? AND f.parent_path=?
			ORDER BY f.name, f.id
			LIMIT ? OFFSET ?`,
			int64(libraryID), normParent, rem, offset)
		if err != nil {
			return PersonalDirectoryPage{}, err
		}
		for frows.Next() {
			var fd PersonalFolder
			if err := frows.Scan(&fd.ID, &fd.Path, &fd.ParentPath, &fd.Name, &fd.ChildCount); err != nil {
				_ = frows.Close()
				return PersonalDirectoryPage{}, err
			}
			fd.LibraryID = libraryID
			fd.ParentID = parentFolderID
			page.Folders = append(page.Folders, fd)
		}
		if err := frows.Err(); err != nil {
			_ = frows.Close()
			return PersonalDirectoryPage{}, err
		}
		_ = frows.Close()
		rem -= len(page.Folders)
	}

	if includeItems && rem > 0 && page.ItemTotal > 0 {
		itemOffset := 0
		if offset > page.FolderTotal {
			itemOffset = offset - page.FolderTotal
		}
		orderBy := `p.title, p.file_id`
		if sortByMtimeDesc {
			orderBy = `p.mtime DESC, p.file_id DESC`
		}
		items, err := s.queryPersonalItems(ctx,
			`SELECT p.file_id, f.root_id, p.library_id, p.parent_path, f.relpath, p.folder_chain, p.title, f.size, p.mtime, f.probe, ?
			FROM local_personal p
			JOIN local_files f ON f.id=p.file_id
			WHERE p.library_id=? AND p.parent_path=?
			ORDER BY `+orderBy+`
			LIMIT ? OFFSET ?`,
			parentFolderID, int64(libraryID), normParent, rem, itemOffset)
		if err != nil {
			return PersonalDirectoryPage{}, err
		}
		page.Items = items
	}
	return page, nil
}

// ListPersonalFolders lists personal subfolders under parentPath ("" for root),
// optionally recursively across the folder subtree, paged in SQL.
func (s *Service) ListPersonalFolders(ctx context.Context, libraryID core.LibraryID, parentPath string, recursive bool, limit, offset int) ([]PersonalFolder, int, error) {
	if s == nil || !libraryAllowed(ctx, libraryID) {
		return nil, 0, nil
	}
	normParent, err := normalizeDirPrefix(parentPath)
	if err != nil {
		return nil, 0, err
	}
	if !recursive {
		page, err := s.ListPersonalDirectoryFiltered(ctx, libraryID, normParent, true, false, false, limit, offset)
		return page.Folders, page.FolderTotal, err
	}
	limit, offset = normalizePersonalPageBounds(limit, offset)
	where := `f.library_id=?`
	args := []any{int64(libraryID)}
	if normParent != "" {
		var pid int64
		err := s.db.QueryRowContext(ctx,
			`SELECT id FROM local_personal_folders WHERE library_id=? AND path=?`,
			int64(libraryID), normParent).Scan(&pid)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, 0, ErrNotFound
		}
		if err != nil {
			return nil, 0, err
		}
		where += ` AND f.path>=? AND f.path<?`
		args = append(args, normParent+"/", normParent+"0")
	}
	var total int
	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM local_personal_folders f WHERE `+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	if total == 0 || offset >= total {
		return nil, total, nil
	}
	qArgs := append(slices.Clone(args), limit, offset)
	rows, err := s.db.QueryContext(ctx,
		`SELECT f.id, f.path, f.parent_path, f.name, COALESCE(pf.id, 0),
			(SELECT COUNT(*) FROM local_personal_folders c WHERE c.library_id=f.library_id AND c.parent_path=f.path) +
			(SELECT COUNT(*) FROM local_personal p WHERE p.library_id=f.library_id AND p.parent_path=f.path)
		FROM local_personal_folders f
		LEFT JOIN local_personal_folders pf ON pf.library_id=f.library_id AND pf.path=f.parent_path
		WHERE `+where+`
		ORDER BY f.name, f.id
		LIMIT ? OFFSET ?`,
		qArgs...)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()
	var out []PersonalFolder
	for rows.Next() {
		var fd PersonalFolder
		if err := rows.Scan(&fd.ID, &fd.Path, &fd.ParentPath, &fd.Name, &fd.ParentID, &fd.ChildCount); err != nil {
			return nil, 0, err
		}
		fd.LibraryID = libraryID
		out = append(out, fd)
	}
	return out, total, rows.Err()
}

// ListPersonalVideos lists all personal video leaves of a library across every
// folder, ordered by title or mtime descending, paged in SQL.
func (s *Service) ListPersonalVideos(ctx context.Context, libraryID core.LibraryID, sortByMtimeDesc bool, limit, offset int) ([]PersonalItem, int, error) {
	return s.ListPersonalSubtreeVideos(ctx, libraryID, "", sortByMtimeDesc, limit, offset)
}

// ListPersonalSubtreeVideos lists personal video leaves recursively under
// parentPath ("" for the entire library), ordered by title or mtime descending,
// paged in SQL.
func (s *Service) ListPersonalSubtreeVideos(ctx context.Context, libraryID core.LibraryID, parentPath string, sortByMtimeDesc bool, limit, offset int) ([]PersonalItem, int, error) {
	if s == nil || !libraryAllowed(ctx, libraryID) {
		return nil, 0, nil
	}
	normParent, err := normalizeDirPrefix(parentPath)
	if err != nil {
		return nil, 0, err
	}
	limit, offset = normalizePersonalPageBounds(limit, offset)
	where := `p.library_id=?`
	args := []any{int64(libraryID)}
	if normParent != "" {
		var pid int64
		err := s.db.QueryRowContext(ctx,
			`SELECT id FROM local_personal_folders WHERE library_id=? AND path=?`,
			int64(libraryID), normParent).Scan(&pid)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, 0, ErrNotFound
		}
		if err != nil {
			return nil, 0, err
		}
		where += ` AND (p.parent_path=? OR (p.parent_path>=? AND p.parent_path<?))`
		args = append(args, normParent, normParent+"/", normParent+"0")
	}
	var total int
	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM local_personal p WHERE `+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	if total == 0 || offset >= total {
		return nil, total, nil
	}
	orderBy := `p.title, p.file_id`
	if sortByMtimeDesc {
		orderBy = `p.mtime DESC, p.file_id DESC`
	}
	qArgs := append(slices.Clone(args), limit, offset)
	items, err := s.queryPersonalItems(ctx,
		`SELECT p.file_id, f.root_id, p.library_id, p.parent_path, f.relpath, p.folder_chain, p.title, f.size, p.mtime, f.probe, COALESCE(pf.id, 0)
		FROM local_personal p
		JOIN local_files f ON f.id=p.file_id
		LEFT JOIN local_personal_folders pf ON pf.library_id=p.library_id AND pf.path=p.parent_path
		WHERE `+where+`
		ORDER BY `+orderBy+`
		LIMIT ? OFFSET ?`,
		qArgs...)
	return items, total, err
}

// ListRecentPersonal returns the most-recent personal video leaves of libraryID
// ordered by file mtime descending (standing Recently added fallback when no
// release date exists). Uses local_personal_mtime index.
func (s *Service) ListRecentPersonal(ctx context.Context, libraryID core.LibraryID, limit int) ([]PersonalItem, error) {
	if s == nil || !libraryAllowed(ctx, libraryID) {
		return nil, nil
	}
	limit, _ = normalizePersonalPageBounds(limit, 0)
	return s.queryPersonalItems(ctx,
		`SELECT p.file_id, f.root_id, p.library_id, p.parent_path, f.relpath, p.folder_chain, p.title, f.size, p.mtime, f.probe, COALESCE(pf.id, 0)
		FROM local_personal p
		JOIN local_files f ON f.id=p.file_id
		LEFT JOIN local_personal_folders pf ON pf.library_id=p.library_id AND pf.path=p.parent_path
		WHERE p.library_id=?
		ORDER BY p.mtime DESC, p.file_id DESC
		LIMIT ?`, int64(libraryID), limit)
}

func (s *Service) queryPersonalItems(ctx context.Context, query string, args ...any) ([]PersonalItem, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []PersonalItem
	for rows.Next() {
		var it PersonalItem
		var libID, mt, parentFolderID int64
		var chain string
		var probe sql.NullString
		if err := rows.Scan(
			&it.FileID, &it.RootID, &libID, &it.ParentPath, &it.RelPath,
			&chain, &it.Title, &it.Size, &mt, &probe, &parentFolderID,
		); err != nil {
			return nil, err
		}
		it.LibraryID = core.LibraryID(libID)
		it.ParentFolderID = parentFolderID
		it.ModTime = nanoOrZero(mt)
		_ = json.Unmarshal([]byte(chain), &it.FolderChain)
		it.Duration = probeDuration(probe.String)
		out = append(out, it)
	}
	return out, rows.Err()
}

// PersonalRelease constructs the direct local-file Release for a personal video
// item, populated from stored probe facts when available.
func (s *Service) PersonalRelease(ctx context.Context, item PersonalItem, rawProbe string) core.Release {
	name := path.Base(item.RelPath)
	info := releaseparse.Parse(name)
	info.Title = item.Title
	size := item.Size
	if p, ok := ParseProbe(rawProbe); ok {
		p.ApplyTo(&info)
		if size <= 0 && p.Info.Size > 0 {
			size = p.Info.Size
		}
	}
	if s != nil {
		if parts, err := s.PartsOf(ctx, item.FileID); err == nil && len(parts) > 1 {
			if total, terr := s.partsTotalSize(ctx, item.FileID, parts); terr == nil && total > size {
				size = total
			}
		}
	}
	guid := GUIDFor(item.FileID)
	return core.Release{
		ID:       ReleaseIDFor(guid),
		GUID:     guid,
		Name:     name,
		Indexer:  "Local files",
		Protocol: "direct",
		Size:     size,
		Info:     info,
		Category: 2000,
		PubDate:  item.ModTime,
		Grabs:    1_000_000,
	}
}
