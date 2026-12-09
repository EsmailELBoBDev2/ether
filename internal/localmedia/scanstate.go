package localmedia

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"
)

// This file is the Service side of the scanner's State contract
// (internal/localmedia/scan.State, wave 1 A). The shapes match the
// scanner's field for field; wave 2 adapts between the two packages'
// types. Everything here is per-directory; nothing loads a whole tree.

// RootRecord is what the scanner remembers about a root.
type RootRecord struct {
	Device             string
	FileCount          int64
	DirTimesUnreliable bool
}

func parseRootID(s string) (int64, error) {
	id, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	if err != nil || id <= 0 {
		return 0, ErrInvalid
	}
	return id, nil
}

// ScanStateDir returns the recorded fingerprint for one directory rel path
// ("" is the root itself).
func (s *Service) ScanStateDir(ctx context.Context, rootID int64, rel string) (DirFingerprint, bool, error) {
	var mt, count int64
	err := s.db.QueryRowContext(ctx, `SELECT mtime, entry_count FROM local_dirs WHERE root_id=? AND relpath=?`,
		rootID, rel).Scan(&mt, &count)
	if errors.Is(err, sql.ErrNoRows) {
		return DirFingerprint{}, false, nil
	}
	if err != nil {
		return DirFingerprint{}, false, err
	}
	return DirFingerprint{RelPath: rel, ModTime: unixOrZero(mt), EntryCount: count}, true, nil
}

// ScanStateFiles returns the entries recorded directly inside dirRel,
// EXCLUDING struck rows (missing_since set): a struck file is out of the
// scanner's state, so if it reappears it comes back as Added and the
// strike clears in ApplyChanges.
func (s *Service) ScanStateFiles(ctx context.Context, rootID int64, dirRel string) ([]Entry, error) {
	files, err := s.ListFilesInDir(ctx, rootID, dirRel)
	if err != nil {
		return nil, err
	}
	out := make([]Entry, 0, len(files))
	for _, f := range files {
		if !f.MissingSince.IsZero() {
			continue
		}
		out = append(out, Entry{
			RootID: strconv.FormatInt(rootID, 10), RelPath: f.RelPath,
			DiskRelPath: f.DiskRelPath, Size: f.Size, ModTime: f.ModTime,
			Key: f.Key, Kind: f.Kind, Unreadable: f.Unreadable,
		})
	}
	return out, nil
}

// ScanStateDirs returns the rel paths of directories recorded directly
// inside parentRel, from the (root_id, relpath) primary key.
func (s *Service) ScanStateDirs(ctx context.Context, rootID int64, parentRel string) ([]string, error) {
	prefix := ""
	if parentRel != "" {
		prefix = parentRel + "/"
	}
	rows, err := s.db.QueryContext(ctx, `SELECT relpath FROM local_dirs
		WHERE root_id=? AND relpath LIKE ? ESCAPE '\' ORDER BY relpath`,
		rootID, escapeLike(prefix)+"%")
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var rel string
		if err := rows.Scan(&rel); err != nil {
			return nil, err
		}
		rest := strings.TrimPrefix(rel, prefix)
		if rest == "" || strings.Contains(rest, "/") {
			continue
		}
		out = append(out, rel)
	}
	return out, rows.Err()
}

func escapeLike(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(s)
}

// ScanStateRootRecord returns the recorded root identity, if any.
func (s *Service) ScanStateRootRecord(ctx context.Context, rootID int64) (RootRecord, bool, error) {
	root, err := s.GetRoot(ctx, rootID)
	if errors.Is(err, ErrNotFound) {
		return RootRecord{}, false, nil
	}
	if err != nil {
		return RootRecord{}, false, err
	}
	if root.DeviceID == "" && root.FileCount == 0 {
		return RootRecord{}, false, nil
	}
	return RootRecord{Device: root.DeviceID, FileCount: root.FileCount, DirTimesUnreliable: root.DirTimesUnreliable}, true, nil
}

// ConfirmMissing removes struck rows whose strike predates the current
// scan (missing_since < last_scan_started) and that have not reappeared —
// the second half of the two-strike rule. dirPrefix limits confirmation
// to one directory subtree (a targeted rescan); "" means the whole root.
// It does nothing while the root is offline. MarkScanFinished calls it
// for the whole root; wave 2 calls it with a prefix after a targeted
// rescan of one directory.
func (s *Service) ConfirmMissing(ctx context.Context, rootID int64, dirPrefix string) (int, error) {
	root, err := s.GetRoot(ctx, rootID)
	if err != nil {
		return 0, err
	}
	if !root.Online || root.LastScanStarted.IsZero() {
		return 0, nil
	}
	started := root.LastScanStarted.Unix()
	q := `SELECT ` + fileCols + ` FROM local_files
		WHERE root_id=? AND missing_since>0 AND missing_since<?`
	args := []any{rootID, started}
	if dirPrefix != "" {
		q += ` AND (dir=? OR dir LIKE ? ESCAPE '\')`
		args = append(args, dirPrefix, escapeLike(dirPrefix)+"/%")
	}
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return 0, err
	}
	var struck []File
	for rows.Next() {
		f, err := scanFile(rows)
		if err != nil {
			_ = rows.Close()
			return 0, err
		}
		struck = append(struck, f)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return 0, err
	}
	_ = rows.Close()
	if len(struck) == 0 {
		return 0, nil
	}
	removed := 0
	err = s.inBatches(ctx, len(struck), func(ctx context.Context, lo, hi int) error {
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback() }()
		for _, f := range struck[lo:hi] {
			// Re-check inside the transaction: a file that reappeared
			// since the read has missing_since=0 again.
			var missing int64
			if err := tx.QueryRowContext(ctx, `SELECT missing_since FROM local_files WHERE id=?`, f.ID).Scan(&missing); err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					continue
				}
				return err
			}
			if missing <= 0 || missing >= started {
				continue
			}
			if err := s.deleteFileTx(ctx, tx, f, root.LibraryID); err != nil {
				return err
			}
			removed++
		}
		return tx.Commit()
	})
	if err != nil {
		return removed, err
	}
	return removed, s.refreshCounts(ctx, rootID)
}
