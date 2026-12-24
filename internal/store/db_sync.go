package store

import (
	"os"
	"runtime"
	"strings"
	"sync"
	"time"
)

// syncedFile is a second handle on the database file, only to sync it. On Unix closing
// any handle of a file gives up all locks that this process has on it, SQLite's too, so
// it stays open as long as the gate exists.
type syncedFile struct {
	mu    sync.Mutex
	file  *os.File
	fault func() error // a sync that fails, or takes its time, in tests
}

func (s *syncedFile) sync(path string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fault != nil {
		if err := s.fault(); err != nil {
			return err
		}
	}
	if runtime.GOOS == "windows" {
		// Closing gives up no locks here, and an open handle would keep a restore
		// from replacing the file.
		f, err := os.OpenFile(path, os.O_RDWR, 0)
		if err != nil {
			return err
		}
		defer f.Close()
		return f.Sync()
	}
	now, err := os.Stat(path)
	if err != nil {
		return err
	}
	if s.file != nil {
		if held, err := s.file.Stat(); err != nil || !os.SameFile(held, now) {
			// The file was replaced: nobody has locks on the old one any more.
			_ = s.file.Close()
			s.file = nil
		}
	}
	if s.file == nil {
		if s.file, err = os.OpenFile(path, os.O_RDWR, 0); err != nil {
			return err
		}
	}
	return s.file.Sync()
}

// syncCopied syncs what checkpoints have copied into the database file and not synced,
// because somebody committed meanwhile. The caller doesn't hold the writer's turn, so
// nobody waits for it. SQLite syncs the file itself all the same before it gives up the
// WAL; it then finds nothing left to write. A failure changes nothing: what isn't
// synced goes on counting. It reports whether it synced something.
func (g *writeGate) syncCopied() bool {
	if g == nil {
		return false
	}
	g.mu.Lock()
	unsynced, salt := g.walUnsynced, g.walSalt
	g.mu.Unlock()
	path, isWAL := strings.CutSuffix(g.walPath(), "-wal")
	if unsynced == 0 || !isWAL {
		return false
	}
	began := time.Now()
	if err := g.synced.sync(path); err != nil {
		storeLog().Debug("store: could not sync the database file outside a writer's turn", "err", err)
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.walSalt == salt {
		g.walUnsynced = max(0, g.walUnsynced-unsynced)
	}
	if !g.walTailCopy && began.Sub(g.walTailLast) <= reclaimTailPause || g.walTailCopy && began.Sub(g.walTailLast) < time.Second {
		g.walTailLast = time.Now() // a part of the copy
	}
	return true
}

func (g *writeGate) readerRefused() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.refusedLocked(time.Now())
}
