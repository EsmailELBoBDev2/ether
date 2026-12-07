// Package modlog keeps Ether's moderation log: every change made through the
// owner console and every event that matters, stored so the owner can search
// and filter what happened, like a chat server's audit log.
//
// It never stores request bodies. Console entries carry the route, the path
// values and the result; event entries carry the event's payload after the
// event schema has masked its secret fields.
package modlog

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/braedonsaunders/ether/internal/store"
)

func init() {
	store.Register("modlog", 1, `
CREATE TABLE modlog_entries (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	at_ms INTEGER NOT NULL,
	category TEXT NOT NULL,
	action TEXT NOT NULL,
	label TEXT NOT NULL,
	actor TEXT NOT NULL DEFAULT '',
	actor_id INTEGER NOT NULL DEFAULT 0,
	target TEXT NOT NULL DEFAULT '',
	status INTEGER NOT NULL DEFAULT 0,
	details TEXT NOT NULL DEFAULT ''
);
CREATE INDEX modlog_entries_at ON modlog_entries(at_ms);
CREATE INDEX modlog_entries_category ON modlog_entries(category, id);
`)
}

// Categories group entries for filtering. Events use their domain (the first
// part of the event type); console changes use CategoryConsole.
const (
	CategoryConsole = "console"
	CategoryPlugin  = "plugin"
)

// Bounds keep one entry and the whole log small.
const (
	MaxDetailsBytes = 8 << 10
	maxText         = 300
	DefaultLimit    = 50
	MaxLimit        = 200
	// DefaultRetention is how long entries are kept.
	DefaultRetention = 90 * 24 * time.Hour
	// MaxEntries caps the log; the oldest entries go first.
	MaxEntries = 200_000
	pruneEvery = time.Hour
)

// Entry is one line of the log.
type Entry struct {
	ID       int64           `json:"id"`
	At       time.Time       `json:"at"`
	Category string          `json:"category"`
	Action   string          `json:"action"`
	Label    string          `json:"label"`
	Actor    string          `json:"actor,omitempty"`
	ActorID  int64           `json:"actorId,omitempty"`
	Target   string          `json:"target,omitempty"`
	Status   int             `json:"status,omitempty"`
	Details  json.RawMessage `json:"details,omitempty"`
}

// Query selects a page of entries, newest first.
type Query struct {
	// Q matches label, action, actor, target and details, ignoring case.
	Q string
	// Category keeps one category; empty keeps all.
	Category string
	// Before returns entries older than this id (the previous page's Next).
	Before int64
	Limit  int
}

// CategoryCount is how many entries one category holds.
type CategoryCount struct {
	Category string `json:"category"`
	Count    int64  `json:"count"`
}

// Page is one page of results.
type Page struct {
	Entries    []Entry         `json:"entries"`
	Next       int64           `json:"next,omitempty"`
	Categories []CategoryCount `json:"categories"`
}

// Store reads and writes the log.
type Store struct {
	db        *sql.DB
	now       func() time.Time
	retention time.Duration

	mu        sync.Mutex
	lastPrune time.Time
}

// NewStore returns a Store on db.
func NewStore(db *sql.DB) *Store {
	return &Store{db: db, now: time.Now, retention: DefaultRetention}
}

// Add stores e. A zero At means now. Long text is cut and oversized details
// are dropped rather than refusing the entry.
func (s *Store) Add(ctx context.Context, e Entry) error {
	if s == nil || s.db == nil {
		return nil
	}
	if e.At.IsZero() {
		e.At = s.now()
	}
	details := ""
	if len(e.Details) > 0 && len(e.Details) <= MaxDetailsBytes && json.Valid(e.Details) {
		details = string(e.Details)
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO modlog_entries(at_ms, category, action, label, actor, actor_id, target, status, details)
		 VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		e.At.UnixMilli(), clip(e.Category, 40), clip(e.Action, maxText), clip(e.Label, maxText),
		clip(e.Actor, 80), e.ActorID, clip(e.Target, maxText), e.Status, details)
	if err != nil {
		return err
	}
	s.maybePrune(ctx)
	return nil
}

// List returns one page of entries, newest first, plus the size of every
// category so the console can show its filters.
func (s *Store) List(ctx context.Context, q Query) (Page, error) {
	page := Page{Entries: []Entry{}, Categories: []CategoryCount{}}
	if s == nil || s.db == nil {
		return page, nil
	}
	limit := q.Limit
	if limit <= 0 {
		limit = DefaultLimit
	}
	if limit > MaxLimit {
		limit = MaxLimit
	}
	var where []string
	var args []any
	if c := strings.TrimSpace(q.Category); c != "" {
		where = append(where, "category = ?")
		args = append(args, c)
	}
	if q.Before > 0 {
		where = append(where, "id < ?")
		args = append(args, q.Before)
	}
	if text := strings.ToLower(strings.TrimSpace(q.Q)); text != "" {
		like := "%" + escapeLike(clip(text, 200)) + "%"
		var ors []string
		for _, col := range []string{"label", "action", "actor", "target", "details"} {
			ors = append(ors, "LOWER("+col+") LIKE ? ESCAPE '\\'")
			args = append(args, like)
		}
		where = append(where, "("+strings.Join(ors, " OR ")+")")
	}
	query := `SELECT id, at_ms, category, action, label, actor, actor_id, target, status, details FROM modlog_entries`
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	query += " ORDER BY id DESC LIMIT ?"
	args = append(args, limit+1)
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return page, err
	}
	defer rows.Close()
	for rows.Next() {
		var e Entry
		var atMS int64
		var details string
		if err := rows.Scan(&e.ID, &atMS, &e.Category, &e.Action, &e.Label, &e.Actor, &e.ActorID, &e.Target, &e.Status, &details); err != nil {
			return page, err
		}
		e.At = time.UnixMilli(atMS).UTC()
		if details != "" {
			e.Details = json.RawMessage(details)
		}
		page.Entries = append(page.Entries, e)
	}
	if err := rows.Err(); err != nil {
		return page, err
	}
	if len(page.Entries) > limit {
		page.Entries = page.Entries[:limit]
		page.Next = page.Entries[limit-1].ID
	}
	counts, err := s.db.QueryContext(ctx, `SELECT category, COUNT(*) FROM modlog_entries GROUP BY category ORDER BY category`)
	if err != nil {
		return page, err
	}
	defer counts.Close()
	for counts.Next() {
		var c CategoryCount
		if err := counts.Scan(&c.Category, &c.Count); err != nil {
			return page, err
		}
		page.Categories = append(page.Categories, c)
	}
	return page, counts.Err()
}

// Prune removes entries older than the retention and beyond MaxEntries.
func (s *Store) Prune(ctx context.Context) error {
	if s == nil || s.db == nil {
		return nil
	}
	cutoff := s.now().Add(-s.retention).UnixMilli()
	if _, err := s.db.ExecContext(ctx, `DELETE FROM modlog_entries WHERE at_ms < ?`, cutoff); err != nil {
		return err
	}
	var maxID sql.NullInt64
	if err := s.db.QueryRowContext(ctx, `SELECT MAX(id) FROM modlog_entries`).Scan(&maxID); err != nil {
		return err
	}
	if maxID.Valid && maxID.Int64 > MaxEntries {
		if _, err := s.db.ExecContext(ctx, `DELETE FROM modlog_entries WHERE id <= ?`, maxID.Int64-MaxEntries); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) maybePrune(ctx context.Context) {
	s.mu.Lock()
	now := s.now()
	due := now.Sub(s.lastPrune) >= pruneEvery
	if due {
		s.lastPrune = now
	}
	s.mu.Unlock()
	if due {
		_ = s.Prune(ctx)
	}
}

func clip(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

func escapeLike(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}
