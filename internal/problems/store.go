package problems

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/braedonsaunders/ether/internal/store"
)

func init() {
	store.Register("problems", 1, `
CREATE TABLE problems (
	id TEXT PRIMARY KEY,
	type TEXT NOT NULL,
	subject_kind TEXT NOT NULL DEFAULT '',
	subject_id TEXT NOT NULL DEFAULT '',
	subject_name TEXT NOT NULL DEFAULT '',
	severity TEXT NOT NULL,
	status TEXT NOT NULL,
	headline TEXT NOT NULL DEFAULT '',
	occurrences INTEGER NOT NULL DEFAULT 0,
	first_seen INTEGER NOT NULL,
	last_seen INTEGER NOT NULL,
	resolved_at INTEGER NOT NULL DEFAULT 0,
	resolved_by TEXT NOT NULL DEFAULT '',
	affected TEXT NOT NULL DEFAULT '{}',
	facts TEXT NOT NULL DEFAULT '{}',
	log_lines INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX problems_status_seen ON problems(status, last_seen);
CREATE INDEX problems_subject ON problems(type, subject_id, status);
CREATE TABLE problem_timeline (
	problem_id TEXT NOT NULL,
	seq INTEGER NOT NULL,
	at INTEGER NOT NULL,
	kind TEXT NOT NULL,
	text TEXT NOT NULL,
	detail TEXT NOT NULL DEFAULT '',
	logs TEXT NOT NULL DEFAULT '',
	PRIMARY KEY (problem_id, seq)
);
CREATE TABLE problem_mutes (
	type TEXT NOT NULL,
	subject_id TEXT NOT NULL,
	created_at INTEGER NOT NULL,
	PRIMARY KEY (type, subject_id)
);
`)
	store.Register("problems", 2, `
CREATE TABLE problem_playback_attempts (id TEXT PRIMARY KEY, at INTEGER NOT NULL);
CREATE INDEX problem_playback_attempts_at ON problem_playback_attempts(at);`)
}

// ErrNotFound is returned for an unknown problem id.
var ErrNotFound = errors.New("problem not found")

// record is one stored problem.
type record struct {
	ID          string
	Type        string
	Subject     Subject
	Severity    string
	Status      string
	Headline    string
	Occurrences int
	FirstSeen   time.Time
	LastSeen    time.Time
	ResolvedAt  time.Time
	ResolvedBy  string
	Affected    stored
	Facts       map[string]string
	LogLines    int
}

// stored is the affected column.
type stored struct {
	Viewers []Ref      `json:"viewers,omitempty"`
	Devices []Ref      `json:"devices,omitempty"`
	Titles  []TitleRef `json:"titles,omitempty"`
	Plays   int        `json:"plays,omitempty"`
}

func (r *record) summary() Summary {
	out := Summary{
		ID: r.ID, Type: r.Type, Severity: r.Severity, Status: r.Status, Headline: r.Headline,
		Subject: r.Subject, Occurrences: r.Occurrences, FirstSeen: r.FirstSeen.UTC(), LastSeen: r.LastSeen.UTC(),
		Affected: Affected{Viewers: len(r.Affected.Viewers), Devices: len(r.Affected.Devices), Plays: r.Affected.Plays},
	}
	h := specFor(r.Type).headline(r)
	out.HeadlineKey, out.HeadlineParams = h.key, h.params
	if !r.ResolvedAt.IsZero() && r.Status != StatusOpen {
		at := r.ResolvedAt.UTC()
		out.ResolvedAt = &at
	}
	return out
}

const recordColumns = `id,type,subject_kind,subject_id,subject_name,severity,status,headline,occurrences,first_seen,last_seen,resolved_at,resolved_by,affected,facts,log_lines`

type scanner interface{ Scan(...any) error }

func scanRecord(row scanner) (*record, error) {
	var r record
	var first, last, resolved int64
	var affected, facts string
	if err := row.Scan(&r.ID, &r.Type, &r.Subject.Kind, &r.Subject.ID, &r.Subject.Name, &r.Severity, &r.Status, &r.Headline,
		&r.Occurrences, &first, &last, &resolved, &r.ResolvedBy, &affected, &facts, &r.LogLines); err != nil {
		return nil, err
	}
	r.FirstSeen, r.LastSeen = time.UnixMilli(first).UTC(), time.UnixMilli(last).UTC()
	if resolved > 0 {
		r.ResolvedAt = time.UnixMilli(resolved).UTC()
	}
	_ = json.Unmarshal([]byte(affected), &r.Affected)
	_ = json.Unmarshal([]byte(facts), &r.Facts)
	if r.Facts == nil {
		r.Facts = map[string]string{}
	}
	return &r, nil
}

func (s *Service) get(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, id string) (*record, error) {
	r, err := scanRecord(q.QueryRowContext(ctx, `SELECT `+recordColumns+` FROM problems WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return r, err
}

// latest returns the newest problem for type and subject that is open, or
// was resolved automatically within Window (a flapping problem reopens).
func (s *Service) latest(ctx context.Context, tx *sql.Tx, typ, subjectID string, now time.Time) (*record, error) {
	r, err := scanRecord(tx.QueryRowContext(ctx, `SELECT `+recordColumns+` FROM problems WHERE type=? AND subject_id=? AND status=? ORDER BY last_seen DESC LIMIT 1`, typ, subjectID, StatusOpen))
	if err == nil {
		return r, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	r, err = scanRecord(tx.QueryRowContext(ctx, `SELECT `+recordColumns+` FROM problems WHERE type=? AND subject_id=? AND status=? AND resolved_by<>'owner' AND resolved_at>=? ORDER BY last_seen DESC LIMIT 1`,
		typ, subjectID, StatusResolved, now.Add(-Window).UnixMilli()))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return r, err
}

func (s *Service) insert(ctx context.Context, tx *sql.Tx, r *record) error {
	affected, _ := json.Marshal(r.Affected)
	facts, _ := json.Marshal(r.Facts)
	_, err := tx.ExecContext(ctx, `INSERT INTO problems(`+recordColumns+`) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		r.ID, r.Type, r.Subject.Kind, r.Subject.ID, r.Subject.Name, r.Severity, r.Status, r.Headline, r.Occurrences,
		r.FirstSeen.UnixMilli(), r.LastSeen.UnixMilli(), unixMilli(r.ResolvedAt), r.ResolvedBy, string(affected), string(facts), r.LogLines)
	return err
}

func (s *Service) update(ctx context.Context, tx interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}, r *record) error {
	affected, _ := json.Marshal(r.Affected)
	facts, _ := json.Marshal(r.Facts)
	_, err := tx.ExecContext(ctx, `UPDATE problems SET subject_name=?,severity=?,status=?,headline=?,occurrences=?,last_seen=?,resolved_at=?,resolved_by=?,affected=?,facts=?,log_lines=? WHERE id=?`,
		r.Subject.Name, r.Severity, r.Status, r.Headline, r.Occurrences, r.LastSeen.UnixMilli(), unixMilli(r.ResolvedAt), r.ResolvedBy,
		string(affected), string(facts), r.LogLines, r.ID)
	return err
}

func unixMilli(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixMilli()
}

type execQuerier interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// addStep appends a timeline row and returns its sequence number. The
// oldest rows beyond MaxTimeline are dropped, always keeping the first.
func (s *Service) addStep(ctx context.Context, q execQuerier, problemID string, e TimelineEntry) (int64, error) {
	var seq int64
	if err := q.QueryRowContext(ctx, `SELECT COALESCE(MAX(seq),0)+1 FROM problem_timeline WHERE problem_id=?`, problemID).Scan(&seq); err != nil {
		return 0, err
	}
	detail := ""
	if len(e.Detail) > 0 {
		raw, _ := json.Marshal(e.Detail)
		detail = string(raw)
	}
	logs := ""
	if len(e.Logs) > 0 {
		raw, _ := json.Marshal(e.Logs)
		logs = string(raw)
	}
	if _, err := q.ExecContext(ctx, `INSERT INTO problem_timeline(problem_id,seq,at,kind,text,detail,logs) VALUES(?,?,?,?,?,?,?)`,
		problemID, seq, e.At.UnixMilli(), e.Kind, clip(e.Text, 500), detail, logs); err != nil {
		return 0, err
	}
	if seq > MaxTimeline {
		if _, err := q.ExecContext(ctx, `DELETE FROM problem_timeline WHERE problem_id=? AND seq>1 AND seq<=?`, problemID, seq-MaxTimeline+1); err != nil {
			return 0, err
		}
	}
	return seq, nil
}

func (s *Service) timeline(ctx context.Context, problemID string) ([]TimelineEntry, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT at,kind,text,detail,logs FROM problem_timeline WHERE problem_id=? ORDER BY seq`, problemID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TimelineEntry{}
	for rows.Next() {
		var at int64
		var e TimelineEntry
		var detail, logs string
		if err := rows.Scan(&at, &e.Kind, &e.Text, &detail, &logs); err != nil {
			return nil, err
		}
		e.At = time.UnixMilli(at).UTC()
		if detail != "" {
			_ = json.Unmarshal([]byte(detail), &e.Detail)
		}
		if logs != "" {
			_ = json.Unmarshal([]byte(logs), &e.Logs)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// Query filters the list.
type Query struct {
	Status string
	Q      string
	Type   string
	Limit  int
	Cursor string
}

// List returns one page, newest activity first.
func (s *Service) List(ctx context.Context, q Query) (Page, error) {
	page := Page{Items: []Summary{}}
	limit := q.Limit
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	where := []string{}
	args := []any{}
	switch q.Status {
	case "", StatusOpen:
		where = append(where, "status=?")
		args = append(args, StatusOpen)
	case StatusResolved:
		where = append(where, "status IN (?,?)")
		args = append(args, StatusResolved, StatusMuted)
	case StatusMuted:
		where = append(where, "status=?")
		args = append(args, StatusMuted)
	default:
		return page, fmt.Errorf("unknown status %q", q.Status)
	}
	if t := strings.TrimSpace(q.Type); t != "" {
		where = append(where, "type=?")
		args = append(args, t)
	}
	if text := strings.ToLower(strings.TrimSpace(q.Q)); text != "" {
		like := "%" + escapeLike(text) + "%"
		where = append(where, `(LOWER(headline) LIKE ? ESCAPE '\' OR LOWER(subject_name) LIKE ? ESCAPE '\' OR LOWER(type) LIKE ? ESCAPE '\')`)
		args = append(args, like, like, like)
	}
	if q.Cursor != "" {
		ms, id, ok := strings.Cut(q.Cursor, ":")
		at, err := strconv.ParseInt(ms, 10, 64)
		if !ok || err != nil {
			return page, fmt.Errorf("bad cursor")
		}
		where = append(where, "(last_seen<? OR (last_seen=? AND id<?))")
		args = append(args, at, at, id)
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+recordColumns+` FROM problems WHERE `+strings.Join(where, " AND ")+
		` ORDER BY last_seen DESC, id DESC LIMIT ?`, append(args, limit+1)...)
	if err != nil {
		return page, err
	}
	defer rows.Close()
	for rows.Next() {
		r, err := scanRecord(rows)
		if err != nil {
			return page, err
		}
		if len(page.Items) == limit {
			last := page.Items[len(page.Items)-1]
			page.NextCursor = fmt.Sprintf("%d:%s", last.LastSeen.UnixMilli(), last.ID)
			break
		}
		page.Items = append(page.Items, r.summary())
	}
	if err := rows.Err(); err != nil {
		return page, err
	}
	page.Counts, err = s.counts(ctx)
	return page, err
}

func (s *Service) counts(ctx context.Context) (Counts, error) {
	var c Counts
	rows, err := s.db.QueryContext(ctx, `SELECT status, COUNT(*) FROM problems GROUP BY status`)
	if err != nil {
		return c, err
	}
	defer rows.Close()
	for rows.Next() {
		var status string
		var n int
		if err := rows.Scan(&status, &n); err != nil {
			return c, err
		}
		if status == StatusOpen {
			c.Open += n
		} else {
			c.Resolved += n
		}
	}
	return c, rows.Err()
}

// refreshBadge recounts open problems for the top bar (indexed by status).
func (s *Service) refreshBadge(ctx context.Context) {
	var b Badge
	rows, err := s.db.QueryContext(ctx, `SELECT severity, COUNT(*) FROM problems WHERE status=? GROUP BY severity`, StatusOpen)
	if err != nil {
		return
	}
	defer rows.Close()
	for rows.Next() {
		var sev string
		var n int
		if rows.Scan(&sev, &n) == nil {
			b.Open += n
			if sev == Critical {
				b.Critical += n
			}
		}
	}
	if rows.Err() == nil {
		s.badge.Store(&b)
		s.badgeAt.Store(s.now().UnixMilli())
	}
}

// prune drops resolved problems past Retention and the oldest resolved ones
// beyond MaxProblems.
func (s *Service) prune(ctx context.Context) error {
	cutoff := s.now().Add(-Retention).UnixMilli()
	if _, err := s.db.ExecContext(ctx, `DELETE FROM problem_playback_attempts WHERE at<?`, cutoff); err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM problem_timeline WHERE problem_id IN (SELECT id FROM problems WHERE status<>? AND last_seen<?)`, StatusOpen, cutoff); err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM problems WHERE status<>? AND last_seen<?`, StatusOpen, cutoff); err != nil {
		return err
	}
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM problems`).Scan(&n); err != nil || n <= MaxProblems {
		return err
	}
	var edge int64
	err := s.db.QueryRowContext(ctx, `SELECT last_seen FROM problems WHERE status<>? ORDER BY last_seen ASC LIMIT 1 OFFSET ?`, StatusOpen, n-MaxProblems).Scan(&edge)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM problem_timeline WHERE problem_id IN (SELECT id FROM problems WHERE status<>? AND last_seen<?)`, StatusOpen, edge); err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `DELETE FROM problems WHERE status<>? AND last_seen<?`, StatusOpen, edge)
	return err
}

func newID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "prb_" + hex.EncodeToString(b[:])
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && (s[cut]&0xC0) == 0x80 {
		cut--
	}
	return s[:cut] + "…"
}

func escapeLike(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(s)
}
