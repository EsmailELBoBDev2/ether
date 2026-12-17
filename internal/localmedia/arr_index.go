package localmedia

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"

	"github.com/braedonsaunders/ether/internal/localmedia/identify"
	"github.com/braedonsaunders/ether/internal/localmedia/scan"
)

// ArrScanRow keeps the index facts separate from the source media payload.
// The latter is decoded only when the scanner emits a changed file.
type ArrScanRow struct {
	scan.IndexedFile
	Payload []byte
}

type arrScanIndex struct {
	db   *sql.DB
	path string
}

func newArrScanIndex(ctx context.Context) (*arrScanIndex, error) {
	file, err := os.CreateTemp("", "ether-arr-scan-*.sqlite")
	if err != nil {
		return nil, err
	}
	name := file.Name()
	if err := file.Close(); err != nil {
		_ = os.Remove(name)
		return nil, err
	}
	uri := url.URL{Scheme: "file", Path: filepath.ToSlash(name)}
	db, err := sql.Open("sqlite", uri.String()+"?_pragma=journal_mode(OFF)&_pragma=cache_size(-2048)")
	if err != nil {
		_ = os.Remove(name)
		return nil, err
	}
	db.SetMaxOpenConns(1)
	idx := &arrScanIndex{db: db, path: name}
	_, err = db.ExecContext(ctx, `
		CREATE TABLE files (
			rel TEXT PRIMARY KEY, dir TEXT NOT NULL, key TEXT NOT NULL, size INTEGER NOT NULL,
			previous TEXT NOT NULL, disk TEXT NOT NULL, revision TEXT NOT NULL, payload BLOB NOT NULL
		);
		CREATE INDEX files_dir ON files(dir,rel);
		CREATE INDEX files_key ON files(key);
		CREATE TABLE folders (path TEXT PRIMARY KEY, stamp TEXT NOT NULL);
	`)
	if err != nil {
		idx.close()
		return nil, err
	}
	return idx, nil
}

func (idx *arrScanIndex) close() {
	_ = idx.db.Close()
	_ = os.Remove(idx.path)
}

func (idx *arrScanIndex) fill(ctx context.Context, fill func(ArrScanWriter) error) error {
	tx, err := idx.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	stmt, err := tx.PrepareContext(ctx, `INSERT OR REPLACE INTO files(rel,dir,key,size,previous,disk,revision,payload)
		VALUES(?,?,?,?,?,?,?,?)`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	writer := ArrScanWriter{Add: func(rel string, row ArrScanRow) error {
		_, err := stmt.ExecContext(ctx, rel, dirOf(rel), row.IndexKey, row.IndexedSize, row.PreviousPath, row.DiskRelPath, row.IndexRevision, row.Payload)
		return err
	}, ObserveDir: func(path string) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO folders(path,stamp) VALUES(?,?) ON CONFLICT(path) DO NOTHING`, path, arrFolderStamp(path))
		return err
	}}
	if err := fill(writer); err != nil {
		return err
	}
	return tx.Commit()
}

func (idx *arrScanIndex) Directory(ctx context.Context, dir string) (map[string]scan.IndexedFile, error) {
	rows, err := idx.db.QueryContext(ctx, `SELECT rel,key,size,previous,disk,revision FROM files WHERE dir=?`, dir)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out map[string]scan.IndexedFile
	for rows.Next() {
		var rel string
		var f scan.IndexedFile
		if err := rows.Scan(&rel, &f.IndexKey, &f.IndexedSize, &f.PreviousPath, &f.DiskRelPath, &f.IndexRevision); err != nil {
			return nil, err
		}
		if out == nil {
			out = map[string]scan.IndexedFile{}
		}
		out[rel] = f
	}
	return out, rows.Err()
}

func (idx *arrScanIndex) NextDirectory(ctx context.Context, after string) (string, bool, error) {
	var dir string
	err := idx.db.QueryRowContext(ctx, `SELECT dir FROM files WHERE dir>? ORDER BY dir LIMIT 1`, after).Scan(&dir)
	return dir, err == nil, ignoreNoRows(err)
}

func (idx *arrScanIndex) Record(ctx context.Context, rel string) (scan.IndexedFile, error) {
	var f scan.IndexedFile
	err := idx.db.QueryRowContext(ctx, `SELECT key,size,previous,disk,revision FROM files WHERE rel=?`, rel).
		Scan(&f.IndexKey, &f.IndexedSize, &f.PreviousPath, &f.DiskRelPath, &f.IndexRevision)
	return f, ignoreNoRows(err)
}

func (idx *arrScanIndex) Unique(ctx context.Context, key string) (bool, error) {
	var n int
	err := idx.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM (SELECT 1 FROM files WHERE key=? LIMIT 2) candidates`, key).Scan(&n)
	return n == 1, err
}

func (idx *arrScanIndex) info(ctx context.Context, rel string, decode func([]byte, bool) (identify.ArrInfo, error), media bool) (identify.ArrInfo, error) {
	var payload []byte
	err := idx.db.QueryRowContext(ctx, `SELECT payload FROM files WHERE rel=?`, rel).Scan(&payload)
	if err != nil {
		return identify.ArrInfo{}, ignoreNoRows(err)
	}
	return decode(payload, media)
}

func ignoreNoRows(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	return err
}

// ArrScanWriter stages scan rows and the filesystem directories that can
// invalidate their translated paths on the next poll.
type ArrScanWriter struct {
	Add        func(string, ArrScanRow) error
	ObserveDir func(string) error
}

func arrFolderStamp(path string) string {
	info, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "missing"
	}
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%d/%d", info.ModTime().UnixNano(), info.Mode())
}

func (idx *arrScanIndex) foldersUnchanged(ctx context.Context) (bool, error) {
	rows, err := idx.db.QueryContext(ctx, `SELECT path,stamp FROM folders`)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var path, stamp string
		if err := rows.Scan(&path, &stamp); err != nil {
			return false, err
		}
		if stamp == "" || stamp != arrFolderStamp(path) {
			return false, nil
		}
	}
	return rows.Err() == nil, rows.Err()
}
