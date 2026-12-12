package resolver

import (
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"maps"
	"strings"
	"sync/atomic"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/releaseparse"
	"github.com/braedonsaunders/ether/internal/store"
)

const maxChapterFiles = 50_000

func init() {
	store.Register("resolver_chapter_files", 1, `
CREATE TABLE resolver_chapter_files (
  file_key TEXT PRIMARY KEY,
  release_group TEXT NOT NULL,
  has_chapters INTEGER NOT NULL,
  observed_order BIGINT NOT NULL
);
CREATE INDEX resolver_chapter_files_order ON resolver_chapter_files(observed_order);`)
}

type chapterFile struct {
	key, group  string
	hasChapters bool
}

type chapterTally struct{ files, withChapters int }

func (t chapterTally) qualifies() bool {
	return t.files >= 3 && t.withChapters*100 >= t.files*70
}

// The bookkeeping worker owns the file history and tallies. Ranking takes
// one read-only snapshot per pass and never waits for the worker.
type chapterLearning struct {
	loaded bool
	order  int64
	files  map[string]*list.Element
	oldest list.List
	groups map[string]chapterTally
	likely atomic.Pointer[map[string]bool]
}

func chapterGroup(rel core.Release) string {
	group := rel.Info.Group
	if group == "" {
		group = releaseparse.Parse(rel.Name).Group
	}
	group = strings.ToLower(strings.TrimSpace(strings.Trim(strings.TrimSpace(group), "[]()")))
	switch group {
	case "", "unknown", "nogrp", "nogroup", "no group", "noname", "none", "?", "-":
		return ""
	}
	return group
}

// RecordChapterProbe queues the verdict of an existing probe. A release
// name identifies the same file across indexers, with packs scoped to the
// selected episode or member.
func (s *Service) RecordChapterProbe(rel core.Release, hasChapters bool) {
	if s == nil || (rel.Info.FullSeason && !rel.HasFileOrEpisodeScope()) {
		return
	}
	group := chapterGroup(rel)
	if group == "" {
		return
	}
	key := strings.ToLower(strings.TrimSpace(rel.Name))
	if key == "" {
		if rel.ID == "" {
			return
		}
		key = "id:" + rel.ID
	}
	digest := sha256.Sum256([]byte(rel.ScopedContentID(key)))
	file := chapterFile{key: hex.EncodeToString(digest[:]), group: group, hasChapters: hasChapters}
	s.queueBookkeeping(bookkeepingJob{write: func(ctx context.Context) {
		ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		if err := s.learnChapterFile(ctx, file); err != nil {
			s.log.Debug("resolver chapter verdict not saved", "err", err)
		}
	}})
}

func (s *Service) loadChapterFiles(ctx context.Context) error {
	c := &s.chapters
	if c.loaded {
		return nil
	}
	c.files = make(map[string]*list.Element)
	c.oldest.Init()
	c.groups = make(map[string]chapterTally)
	c.order = 0
	if s.db != nil {
		rows, err := s.db.QueryContext(ctx, `
SELECT file_key, release_group, has_chapters, observed_order
FROM resolver_chapter_files ORDER BY observed_order DESC, file_key DESC LIMIT ?`, maxChapterFiles)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var file chapterFile
			var hasChapters int
			var order int64
			if err := rows.Scan(&file.key, &file.group, &hasChapters, &order); err != nil {
				return err
			}
			file.hasChapters = hasChapters == 1
			c.files[file.key] = c.oldest.PushFront(file)
			c.adjust(file, 1)
			c.order = max(c.order, order)
		}
		if err := rows.Err(); err != nil {
			return err
		}
	}
	likely := make(map[string]bool)
	for group, tally := range c.groups {
		if tally.qualifies() {
			likely[group] = true
		}
	}
	c.likely.Store(&likely)
	c.loaded = true
	return nil
}

func (c *chapterLearning) adjust(file chapterFile, delta int) {
	tally := c.groups[file.group]
	tally.files += delta
	if file.hasChapters {
		tally.withChapters += delta
	}
	if tally.files == 0 {
		delete(c.groups, file.group)
	} else {
		c.groups[file.group] = tally
	}
}

func (s *Service) learnChapterFile(ctx context.Context, file chapterFile) error {
	if err := s.loadChapterFiles(ctx); err != nil {
		return err
	}
	c := &s.chapters
	remove := c.files[file.key]
	if remove != nil && remove.Value.(chapterFile) == file {
		return nil
	}
	if remove == nil && len(c.files) >= maxChapterFiles {
		remove = c.oldest.Front()
	}
	var previous chapterFile
	if remove != nil {
		previous = remove.Value.(chapterFile)
	}
	if s.db != nil {
		if err := s.saveChapterFile(ctx, file, previous.key, c.order+1); err != nil {
			return err
		}
	}
	c.order++
	if remove != nil {
		c.adjust(previous, -1)
		c.oldest.Remove(remove)
		delete(c.files, previous.key)
	}
	c.files[file.key] = c.oldest.PushBack(file)
	c.adjust(file, 1)

	likely := *c.likely.Load()
	if likely[file.group] != c.groups[file.group].qualifies() ||
		likely[previous.group] != c.groups[previous.group].qualifies() {
		next := maps.Clone(likely)
		for _, group := range []string{file.group, previous.group} {
			if c.groups[group].qualifies() {
				next[group] = true
			} else {
				delete(next, group)
			}
		}
		c.likely.Store(&next)
	}
	return nil
}

func (s *Service) saveChapterFile(ctx context.Context, file chapterFile, previousKey string, order int64) error {
	const upsert = `
INSERT INTO resolver_chapter_files (file_key, release_group, has_chapters, observed_order)
VALUES (?, ?, ?, ?)
ON CONFLICT(file_key) DO UPDATE SET release_group=excluded.release_group,
  has_chapters=excluded.has_chapters, observed_order=excluded.observed_order`
	if previousKey == "" || previousKey == file.key {
		_, err := s.db.ExecContext(ctx, upsert, file.key, file.group, store.BoolInt(file.hasChapters), order)
		return err
	}
	tx, cleanup, err := store.BeginJoinedTx(ctx, s.db)
	if err != nil {
		return err
	}
	defer cleanup()
	if _, err = tx.ExecContext(ctx, "DELETE FROM resolver_chapter_files WHERE file_key=?", previousKey); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, upsert, file.key, file.group, store.BoolInt(file.hasChapters), order); err != nil {
		return err
	}
	return tx.Commit()
}
