package artwork

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"image"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/braedonsaunders/ether/internal/segcache"
	"github.com/braedonsaunders/ether/internal/store"
)

const artworkPackSize = 64 << 20

var errArtworkDiskReserve = errors.New("artwork vault needs free disk space")

func init() {
	store.Register("artwork_vault", 1, `
CREATE TABLE artwork_packs (node TEXT NOT NULL, pack TEXT NOT NULL, bytes BIGINT NOT NULL, PRIMARY KEY(node,pack));
CREATE TABLE artwork_entries (
 node TEXT NOT NULL, key TEXT NOT NULL, pack TEXT NOT NULL, off BIGINT NOT NULL, bytes BIGINT NOT NULL,
 content_type TEXT NOT NULL, width INTEGER NOT NULL, height INTEGER NOT NULL, digest TEXT NOT NULL,
 kept INTEGER NOT NULL, used BIGINT NOT NULL, blurhash TEXT, thumbhash TEXT, palette TEXT, PRIMARY KEY(node,key)
);
CREATE INDEX artwork_entries_pack ON artwork_entries(node,pack);
CREATE INDEX artwork_entries_lru ON artwork_entries(node,kept,used);
CREATE INDEX artwork_entries_digest ON artwork_entries(node,digest,kept);
CREATE TABLE artwork_home_titles (key BIGINT PRIMARY KEY);
CREATE TABLE artwork_budget (node TEXT PRIMARY KEY, bytes BIGINT NOT NULL);
`)
}

type ArtworkStorage struct {
	TotalBytes   int64 `json:"totalBytes"`
	KeptBytes    int64 `json:"keptBytes"`
	WorkingBytes int64 `json:"workingBytes"`
	Images       int64 `json:"images"`
	Packs        int64 `json:"packs"`
	BudgetBytes  int64 `json:"budgetBytes"`
	FixedBytes   int64 `json:"fixedBytes"`
	Locked       bool  `json:"locked"`
}

type packStore struct {
	db        *sql.DB
	node, dir string
	log       *slog.Logger
	diskUsage segcache.DiskUsageFunc
	limit     atomic.Int64
	fixed     atomic.Int64
	locked    bool

	// Serializes pack publication, rotation and index updates. Readers hold
	// only the file pool lock while doing their positioned read.
	writeMu       sync.Mutex
	active        *os.File
	activeName    string
	activeEntries int
	end           int64
	filesMu       sync.Mutex
	files         map[string]*os.File
	ready         atomic.Bool
	wake          chan struct{}
	touches       chan string
	initialized   chan struct{}
}

func (v *packStore) run(ctx context.Context, legacy string) {
	defer func() {
		v.writeMu.Lock()
		v.ready.Store(false)
		if v.active != nil {
			_ = v.active.Close()
		}
		v.writeMu.Unlock()
		v.filesMu.Lock()
		defer v.filesMu.Unlock()
		for _, file := range v.files {
			_ = file.Close()
		}
		clear(v.files)
	}()
	if err := v.recover(ctx); err != nil {
		close(v.initialized)
		v.log.Warn("artwork vault recovery failed", "error", err)
		return
	}
	v.updateBudget(ctx)
	v.ready.Store(true)
	close(v.initialized)
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for ctx.Err() == nil {
		if legacy != "" {
			if err := v.migrate(ctx, legacy); err == nil {
				legacy = ""
			} else if ctx.Err() == nil {
				v.log.Warn("artwork cache import paused", "error", err)
			}
		}
		v.flushTouches(ctx)
		v.updateBudget(ctx)
		if err := v.maintain(ctx); err != nil && ctx.Err() == nil {
			v.log.Warn("artwork vault maintenance failed", "error", err)
		}
		select {
		case <-ctx.Done():
		case <-v.wake:
		case <-ticker.C:
		}
	}
}

func (v *packStore) recover(ctx context.Context) error {
	if err := os.MkdirAll(v.dir, 0700); err != nil {
		return err
	}
	files, err := os.ReadDir(v.dir)
	if err != nil {
		return err
	}
	present := make(map[string]bool, len(files))
	for _, file := range files {
		if file.IsDir() || !strings.HasSuffix(file.Name(), ".pack") {
			continue
		}
		present[file.Name()] = true
		var end int64
		err := v.db.QueryRowContext(ctx, `SELECT bytes FROM artwork_packs WHERE node=? AND pack=?`, v.node, file.Name()).Scan(&end)
		path := filepath.Join(v.dir, file.Name())
		if errors.Is(err, sql.ErrNoRows) {
			if err := os.Remove(path); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return err
		}
		info, err := file.Info()
		if err != nil {
			return err
		}
		if info.Size() > end {
			if err := os.Truncate(path, end); err != nil {
				return err
			}
		}
		if info.Size() < end {
			if err := v.repairPack(ctx, file.Name(), info.Size()); err != nil {
				return err
			}
		}
	}
	rows, err := v.db.QueryContext(ctx, `SELECT pack FROM artwork_packs WHERE node=?`, v.node)
	if err != nil {
		return err
	}
	defer rows.Close()
	var missing []string
	for rows.Next() {
		var pack string
		if err := rows.Scan(&pack); err != nil {
			return err
		}
		if !present[pack] {
			missing = append(missing, pack)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, pack := range missing {
		if err := v.repairPack(ctx, pack, 0); err != nil {
			return err
		}
	}
	return nil
}

func (v *packStore) repairPack(ctx context.Context, pack string, size int64) error {
	tx, err := v.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM artwork_entries WHERE node=? AND pack=? AND off+bytes>?`, v.node, pack, size); err != nil {
		return err
	}
	if size == 0 {
		_, err = tx.ExecContext(ctx, `DELETE FROM artwork_packs WHERE node=? AND pack=?`, v.node, pack)
	} else {
		_, err = tx.ExecContext(ctx, `UPDATE artwork_packs SET bytes=? WHERE node=? AND pack=?`, size, v.node, pack)
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}

func (v *packStore) newPack() (*os.File, string, error) {
	file, err := os.CreateTemp(v.dir, "art-*.pack")
	if err != nil {
		return nil, "", err
	}
	// Make the new directory entry durable before the DB can reference it.
	if err := syncArtworkDirectory(v.dir); err != nil {
		_ = file.Close()
		_ = os.Remove(file.Name())
		return nil, "", err
	}
	return file, filepath.Base(file.Name()), nil
}

func (v *packStore) put(ctx context.Context, key string, raw []byte, ct string, kept bool, used time.Time, onlyMissing bool) error {
	if len(raw) == 0 || !v.ready.Load() {
		return nil
	}
	body := artworkPayload(raw)
	if ct == "" {
		ct = sniff(body)
	}
	cfg, _, _ := image.DecodeConfig(bytes.NewReader(body))
	sum := sha256.Sum256(body)
	digest := hex.EncodeToString(sum[:])
	v.writeMu.Lock()
	defer v.writeMu.Unlock()
	if !v.ready.Load() {
		return nil
	}
	var oldKept int
	err := v.db.QueryRowContext(ctx, `SELECT kept FROM artwork_entries WHERE node=? AND key=?`, v.node, key).Scan(&oldKept)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if onlyMissing && err == nil {
		return nil
	}
	if v.diskUsage != nil {
		total, free, err := v.diskUsage()
		if err == nil && free-int64(len(raw)) < segcache.MinFreeBytes(total) {
			return errArtworkDiskReserve
		}
	}
	if v.active == nil || v.end+int64(len(raw)) > artworkPackSize || v.activeEntries >= 1024 {
		if v.active != nil {
			_ = v.active.Close()
		}
		v.active, v.activeName, err = v.newPack()
		v.end, v.activeEntries = 0, 0
		if err != nil {
			return err
		}
	}
	start := v.end
	end := start + int64(len(raw))
	if _, err := v.active.WriteAt(raw, start); err != nil {
		return err
	}
	// Publish offsets only after the bytes are durable. Recovery can discard
	// any append left beyond the last committed high-water mark.
	if err := v.active.Sync(); err != nil {
		return err
	}
	tx, err := v.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `INSERT INTO artwork_packs(node,pack,bytes) VALUES(?,?,?)
ON CONFLICT(node,pack) DO UPDATE SET bytes=excluded.bytes`, v.node, v.activeName, end); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO artwork_entries(node,key,pack,off,bytes,content_type,width,height,digest,kept,used)
VALUES(?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(node,key) DO UPDATE SET pack=excluded.pack,off=excluded.off,bytes=excluded.bytes,
content_type=excluded.content_type,width=excluded.width,height=excluded.height,digest=excluded.digest,used=excluded.used,
blurhash=CASE WHEN artwork_entries.digest=excluded.digest THEN artwork_entries.blurhash END,
thumbhash=CASE WHEN artwork_entries.digest=excluded.digest THEN artwork_entries.thumbhash END,
palette=CASE WHEN artwork_entries.digest=excluded.digest THEN artwork_entries.palette END,
kept=CASE WHEN artwork_entries.kept=1 THEN 1 ELSE excluded.kept END`,
		v.node, key, v.activeName, start, len(raw), ct, cfg.Width, cfg.Height, digest, max(oldKept, boolInt(kept)), used.UnixMilli()); err != nil {
		return err
	}
	// Leave the write cursor beyond these bytes even if Commit returns an
	// ambiguous error. Reusing the offset could overwrite a committed entry.
	v.end = end
	v.activeEntries++
	return tx.Commit()
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func frameArtwork(metadata, data []byte) []byte {
	frame := make([]byte, 0, len(diskMetaMagic)+len(metadata)+1+len(data))
	frame = append(frame, diskMetaMagic...)
	frame = append(frame, metadata...)
	frame = append(frame, '\n')
	return append(frame, data...)
}

func artworkPayload(raw []byte) []byte {
	if bytes.HasPrefix(raw, []byte(diskMetaMagic)) {
		if _, body, ok := bytes.Cut(raw[len(diskMetaMagic):], []byte{'\n'}); ok {
			return body
		}
	}
	return raw
}

func (v *packStore) read(ctx context.Context, key string) ([]byte, string, time.Time, bool) {
	select {
	case <-v.initialized:
	case <-ctx.Done():
		return nil, "", time.Time{}, false
	}
	if !v.ready.Load() {
		return nil, "", time.Time{}, false
	}
	// A compactor can retire a file between the index lookup and open.
	// Retry with the new location in that case.
	for range 2 {
		var pack, ct string
		var off, size, used int64
		if err := v.db.QueryRowContext(ctx, `SELECT pack,off,bytes,content_type,used FROM artwork_entries WHERE node=? AND key=?`, v.node, key).Scan(&pack, &off, &size, &ct, &used); err != nil || size <= 0 || size > artworkPackSize {
			break
		}
		data := make([]byte, size)
		if err := v.readAt(pack, data, off); err == nil {
			return data, ct, time.UnixMilli(used), true
		}
	}
	return nil, "", time.Time{}, false
}

func (v *packStore) readAt(pack string, data []byte, off int64) error {
	v.filesMu.Lock()
	defer v.filesMu.Unlock()
	file := v.files[pack]
	if file == nil {
		var err error
		file, err = os.Open(filepath.Join(v.dir, pack))
		if err != nil {
			return err
		}
		if len(v.files) >= 16 {
			for key, old := range v.files {
				_ = old.Close()
				delete(v.files, key)
				break
			}
		}
		v.files[pack] = file
	}
	_, err := file.ReadAt(data, off)
	return err
}

func (v *packStore) stats(ctx context.Context) (ArtworkStorage, error) {
	s := ArtworkStorage{BudgetBytes: v.limit.Load(), FixedBytes: v.fixed.Load(), Locked: v.locked}
	err := v.db.QueryRowContext(ctx, `SELECT COUNT(*),COALESCE(SUM(bytes),0) FROM artwork_packs WHERE node=?`, v.node).Scan(&s.Packs, &s.TotalBytes)
	if err != nil {
		return s, err
	}
	err = v.db.QueryRowContext(ctx, `SELECT COUNT(*),COALESCE(SUM(CASE WHEN kept=1 THEN bytes ELSE 0 END),0),
COALESCE(SUM(CASE WHEN kept=0 THEN bytes ELSE 0 END),0) FROM artwork_entries WHERE node=?`, v.node).Scan(&s.Images, &s.KeptBytes, &s.WorkingBytes)
	return s, err
}

func (v *packStore) updateBudget(ctx context.Context) {
	if !v.locked {
		var bytes int64
		if err := v.db.QueryRowContext(ctx, `SELECT bytes FROM artwork_budget WHERE node=?`, v.node).Scan(&bytes); err == nil {
			v.fixed.Store(bytes)
		}
	}
	fixed := v.fixed.Load()
	target := fixed
	if target == 0 {
		target = 1 << 30
	}
	if v.diskUsage != nil {
		total, free, err := v.diskUsage()
		if err == nil {
			stats, err := v.stats(ctx)
			if err == nil {
				available := max(free-segcache.MinFreeBytes(total), 0)
				live := stats.KeptBytes + stats.WorkingBytes
				if fixed == 0 {
					// Use 10% of usable space. A 1 GiB baseline retains a
					// useful set of posters, while 10 GiB caps large disks.
					target = min(max((live+available)/10, 1<<30), 10<<30)
				}
				target = min(target, live+available)
			}
		}
	}
	v.limit.Store(target)
}

func (v *packStore) signal() {
	select {
	case v.wake <- struct{}{}:
	default:
	}
}

func (v *packStore) flushTouches(ctx context.Context) {
	seen := make(map[string]bool)
	for range cap(v.touches) {
		select {
		case key := <-v.touches:
			seen[key] = true
		default:
			v.updateTouches(ctx, seen)
			return
		}
	}
	v.updateTouches(ctx, seen)
}

func (v *packStore) updateTouches(ctx context.Context, seen map[string]bool) {
	keys := make([]any, 0, 202)
	now := time.Now().UnixMilli()
	for key := range seen {
		if len(keys) == 0 {
			keys = append(keys, now, v.node)
		}
		keys = append(keys, key)
		if len(keys) == cap(keys) {
			v.touchBatch(ctx, keys)
			keys = keys[:0]
		}
	}
	if len(keys) != 0 {
		v.touchBatch(ctx, keys)
	}
}

func (v *packStore) touchBatch(ctx context.Context, args []any) {
	_, err := v.db.ExecContext(ctx, `UPDATE artwork_entries SET used=? WHERE node=? AND kept=0 AND key IN (`+
		strings.TrimSuffix(strings.Repeat("?,", len(args)-2), ",")+")", args...)
	if err != nil && ctx.Err() == nil {
		v.log.Debug("could not update artwork usage", "error", err)
	}
}

func (v *packStore) maintain(ctx context.Context) error {
	stats, err := v.stats(ctx)
	if err != nil {
		return err
	}
	excess := stats.KeptBytes + stats.WorkingBytes - v.limit.Load()
	if excess > 0 && stats.WorkingBytes > 0 {
		// Limit the index transaction and let the next pass continue.
		_, err = v.db.ExecContext(ctx, `DELETE FROM artwork_entries WHERE node=? AND kept=0 AND key IN (
SELECT key FROM (SELECT key, SUM(bytes) OVER (ORDER BY used,key ROWS UNBOUNDED PRECEDING)-bytes AS prior
FROM artwork_entries WHERE node=? AND kept=0) ranked WHERE prior<? LIMIT 512)`, v.node, v.node, excess)
		if err != nil {
			return err
		}
	}
	return v.compactOne(ctx)
}

type artworkExtent struct {
	key            string
	old, off, size int64
}

func (v *packStore) compactOne(ctx context.Context) error {
	v.writeMu.Lock()
	active := v.activeName
	if active != "" {
		var live int64
		if err := v.db.QueryRowContext(ctx, `SELECT COALESCE(SUM(bytes),0) FROM artwork_entries WHERE node=? AND pack=?`, v.node, active).Scan(&live); err == nil && live*2 <= v.end {
			_ = v.active.Close()
			v.active, v.activeName, v.end, v.activeEntries = nil, "", 0, 0
			active = ""
		}
	}
	v.writeMu.Unlock()
	var pack string
	var live int64
	err := v.db.QueryRowContext(ctx, `SELECT p.pack,COALESCE(SUM(e.bytes),0) FROM artwork_packs p
LEFT JOIN artwork_entries e ON e.node=p.node AND e.pack=p.pack
WHERE p.node=? AND p.pack<>? GROUP BY p.pack,p.bytes HAVING COALESCE(SUM(e.bytes),0)*2<=p.bytes
ORDER BY COALESCE(SUM(e.bytes),0) LIMIT 1`, v.node, active).Scan(&pack, &live)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var extents []artworkExtent
	rows, err := v.db.QueryContext(ctx, `SELECT key,off,bytes FROM artwork_entries WHERE node=? AND pack=? ORDER BY off`, v.node, pack)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var e artworkExtent
		if err := rows.Scan(&e.key, &e.old, &e.size); err != nil {
			return err
		}
		extents = append(extents, e)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	var name string
	var length int64
	if len(extents) != 0 {
		if v.diskUsage != nil {
			total, free, err := v.diskUsage()
			if err == nil && free-live < segcache.MinFreeBytes(total) {
				return nil
			}
		}
		src, err := os.Open(filepath.Join(v.dir, pack))
		if err != nil {
			return err
		}
		defer src.Close()
		out, next, err := v.newPack()
		if err != nil {
			return err
		}
		name = next
		defer out.Close()
		for i := range extents {
			if err := ctx.Err(); err != nil {
				return err
			}
			e := &extents[i]
			e.off = length
			if _, err := io.CopyN(out, io.NewSectionReader(src, e.old, e.size), e.size); err != nil {
				return err
			}
			length += e.size
		}
		if err := out.Sync(); err != nil {
			return err
		}
		// Windows cannot unlink a pack while our copy descriptor is open.
		if err := src.Close(); err != nil {
			return err
		}
	}
	tx, err := v.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if name != "" {
		if _, err := tx.ExecContext(ctx, `INSERT INTO artwork_packs(node,pack,bytes) VALUES(?,?,?)`, v.node, name, length); err != nil {
			return err
		}
		for _, e := range extents {
			if _, err := tx.ExecContext(ctx, `UPDATE artwork_entries SET pack=?,off=? WHERE node=? AND key=? AND pack=? AND off=?`, name, e.off, v.node, e.key, pack, e.old); err != nil {
				return err
			}
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM artwork_packs WHERE node=? AND pack=?`, v.node, pack); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	v.filesMu.Lock()
	defer v.filesMu.Unlock()
	if file := v.files[pack]; file != nil {
		_ = file.Close()
		delete(v.files, pack)
	}
	return os.Remove(filepath.Join(v.dir, pack))
}

func (v *packStore) migrate(ctx context.Context, legacy string) error {
	if legacy == "" {
		return nil
	}
	err := filepath.WalkDir(legacy, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if entry.IsDir() || !entry.Type().IsRegular() || len(entry.Name()) != 40 {
			return nil
		}
		if _, err := hex.DecodeString(entry.Name()); err != nil {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if info.Size() <= 0 || info.Size() > artworkPackSize {
			v.log.Warn("skipping invalid legacy artwork file", "file", entry.Name(), "size", info.Size())
			return os.Remove(path)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if err := v.put(ctx, entry.Name(), raw, "", false, info.ModTime(), true); err != nil {
			return err
		}
		return os.Remove(path)
	})
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return os.RemoveAll(legacy)
}
