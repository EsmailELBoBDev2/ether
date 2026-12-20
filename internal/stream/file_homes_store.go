package stream

import (
	"encoding/hex"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// homeStore keeps file homes in a small log beside the disk cache, so a
// listing cached before a restart is still found after it. A line is
// appended when a listing's file is first registered; the log is read once,
// on the first lookup (never at startup), and rewritten from memory, without
// homes whose release the cache no longer holds, once it grows past twice
// what memory keeps. Memory stays bounded by maxFileHomes, so the log does too.
type homeStore struct {
	dir string
	log *slog.Logger

	loadOnce sync.Once
	mu       sync.Mutex // appends and rewrites; taken before fileHomes.mu
	loaded   bool       // guarded by mu
	lines    int        // lines in the log once loaded, guarded by mu
	rewrite  int        // line count that triggers a rewrite, guarded by mu
}

const homeLogName = "homes"

type storedHome struct {
	id   fileIdentity
	home fileHome
}

func (s *homeStore) path() string { return filepath.Join(s.dir, homeLogName) }

func appendHomeLine(b []byte, r storedHome) []byte {
	b = hex.AppendEncode(b, r.id[:])
	b = append(b, ' ')
	b = strconv.AppendInt(b, int64(r.home.segBase), 10)
	b = append(b, ' ')
	b = strconv.AppendQuote(b, r.home.cacheID)
	return append(b, '\n')
}

func parseHomeLine(line string) (storedHome, bool) {
	var r storedHome
	idHex, rest, ok := strings.Cut(line, " ")
	if !ok || hex.DecodedLen(len(idHex)) != len(r.id) {
		return r, false
	}
	if _, err := hex.Decode(r.id[:], []byte(idHex)); err != nil {
		return r, false
	}
	base, quoted, ok := strings.Cut(rest, " ")
	if !ok {
		return r, false
	}
	n, err := strconv.Atoi(base)
	if err != nil || n < 0 {
		return r, false
	}
	id, err := strconv.Unquote(quoted)
	if err != nil || id == "" {
		return r, false
	}
	r.home = fileHome{cacheID: id, segBase: n}
	return r, true
}

func (s *homeStore) warn(msg string, err error) {
	if s.log != nil {
		s.log.Warn(msg, "err", err)
	}
}

// append adds newly registered homes to the log.
func (s *homeStore) append(add []storedHome, h *fileHomes) {
	var b []byte
	for _, r := range add {
		b = appendHomeLine(b, r)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		s.warn("stream: file homes directory", err)
		return
	}
	f, err := os.OpenFile(s.path(), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		s.warn("stream: file homes log", err)
		return
	}
	_, err = f.Write(b)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		s.warn("stream: file homes log", err)
		return
	}
	s.lines += len(add)
	if s.loaded && s.lines > s.rewrite {
		s.rewriteLocked(h)
	}
}

// load merges the log into h once. Homes registered in memory since start
// stay the most recent; logged homes of releases the cache no longer holds
// are dropped.
func (s *homeStore) load(h *fileHomes) {
	s.loadOnce.Do(func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		data, err := os.ReadFile(s.path())
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			s.warn("stream: file homes log", err)
		}
		// A later line is the more recent home of its file.
		files := map[fileIdentity][]fileHome{}
		last := map[fileIdentity]int{}
		lines := 0
		for line := range strings.SplitSeq(string(data), "\n") {
			r, ok := parseHomeLine(line)
			if !ok {
				continue // a torn last line, or a damaged one
			}
			lines++
			files[r.id] = withHome(files[r.id], r.home)
			last[r.id] = lines
		}
		order := make([]fileIdentity, 0, len(files))
		for id := range files {
			order = append(order, id)
		}
		slices.SortFunc(order, func(a, b fileIdentity) int { return last[a] - last[b] })
		gone := s.evictedIDs(h, files)

		h.mu.Lock()
		for _, id := range order {
			list := slices.DeleteFunc(files[id], func(home fileHome) bool { return gone[home.cacheID] })
			current, live := h.homes.Peek(id)
			if !live && (len(list) == 0 || h.homes.Len() >= maxFileHomes) {
				continue // files registered since start keep their places
			}
			for _, home := range slices.Backward(current) {
				list = withHome(list, home)
			}
			if len(list) > 0 {
				h.homes.Add(id, list)
			}
		}
		held := 0
		for _, list := range h.homes.All() {
			held += len(list)
		}
		h.mu.Unlock()

		s.loaded, s.lines = true, lines
		s.rewrite = 2*held + 1024
		if s.lines > s.rewrite {
			s.rewriteLocked(h)
		}
	})
}

// evictedIDs asks the cache once per release which logged releases it no
// longer holds.
func (s *homeStore) evictedIDs(h *fileHomes, files map[fileIdentity][]fileHome) map[string]bool {
	gone := map[string]bool{}
	seen := map[string]bool{}
	for _, list := range files {
		for _, home := range list {
			if !seen[home.cacheID] {
				seen[home.cacheID] = true
				gone[home.cacheID] = h.evicted(home.cacheID)
			}
		}
	}
	return gone
}

// rewriteLocked replaces the log with what memory holds, least recent first,
// without homes of evicted releases. s.mu must be held.
func (s *homeStore) rewriteLocked(h *fileHomes) {
	var snapshot []storedHome
	h.mu.Lock()
	for id, list := range h.homes.All() {
		// Most recent file first and, per file, most recent home first:
		// reversed below so replaying the log restores both orders.
		for _, home := range list {
			snapshot = append(snapshot, storedHome{id, home})
		}
	}
	h.mu.Unlock()
	slices.Reverse(snapshot)
	gone := map[string]bool{}
	seen := map[string]bool{}
	var b []byte
	written := 0
	for _, r := range snapshot {
		if !seen[r.home.cacheID] {
			seen[r.home.cacheID] = true
			gone[r.home.cacheID] = h.evicted(r.home.cacheID)
		}
		if gone[r.home.cacheID] {
			continue
		}
		b = appendHomeLine(b, r)
		written++
	}
	tmp, err := os.CreateTemp(s.dir, homeLogName+".*.tmp")
	if err != nil {
		s.warn("stream: file homes rewrite", err)
		return
	}
	_, err = tmp.Write(b)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), s.path())
	}
	if err != nil {
		_ = os.Remove(tmp.Name())
		s.warn("stream: file homes rewrite", err)
		return
	}
	s.lines = written
	s.rewrite = 2*written + 1024
}
