package keep

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

var (
	// ErrNotFound is a keep, job or account read that does not exist.
	ErrNotFound = errors.New("keep: not found")
	// ErrStale is a write based on a revision another writer replaced.
	ErrStale = errors.New("keep: changed since it was read")
)

// Scope is what a keep covers.
type Scope string

const (
	ScopeTitle Scope = "title" // one film or episode
	ScopeShow  Scope = "show"  // a whole show (monitoring; not used yet)
)

// AutoSlot is the version slot a Keep press keeps: the automatic version.
const AutoSlot = "auto"

// Keep is one kept title in one slot.
type Keep struct {
	ID              int64
	TitleKey        core.RatingKey
	Scope           Scope
	Slot            string
	Profile         string
	Monitor         json.RawMessage
	TargetProviders []string
	Revision        int64
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

// Reason is why a title is kept.
type Reason struct {
	Reason string // e.g. "owner"
	Source string // who or what asked, when it matters
}

// Hold is one release Ether chose, shared by every keep it fills.
type Hold struct {
	ID         int64
	ReleaseID  string
	Protocol   string
	ContentKey string
	VaultKey   string
	Name       string
	CreatedAt  time.Time
	VerifiedAt time.Time
}

// BoundBy is what made a hold a keep's current choice.
type BoundBy string

const (
	BoundByAdd      BoundBy = "add"      // a verified add at keep time
	BoundByMatch    BoundBy = "match"    // an item already on an account
	BoundByDelivery BoundBy = "delivery" // it played
)

// Binding is a keep's current hold for one title: the kept title, or an
// episode of a kept show.
type Binding struct {
	KeepID       int64
	TitleKey     core.RatingKey
	HoldID       int64 // zero while unbound
	KeepRevision int64
	Revision     int64
	RecentLosses []time.Time
	PutBacks     int
	FilePath     string
	FileSize     int64
	BoundBy      BoundBy
	BoundAt      time.Time
}

// Origin is how a route came to hold a release.
type Origin string

const (
	OriginAdded   Origin = "added"   // Ether added it
	OriginMatched Origin = "matched" // it was already on the account: never removed
	OriginServed  Origin = "served"  // a service without account items serves it
)

// Route is one provider account holding or serving a hold.
type Route struct {
	HoldID         int64
	ProviderID     string
	ItemID         string
	Origin         Origin
	Status         RouteStatus
	Misses         int
	SeenGeneration int64
	SeenAt         time.Time
	UpdatedAt      time.Time
}

// AccountRead is the last complete reads of one account's list.
type AccountRead struct {
	ProviderID         string
	Generation         int64
	CompleteAt         time.Time
	PreviousCompleteAt time.Time
	AttemptedAt        time.Time
	Items              int
	UpdatedAt          time.Time
}

// JobKind is what a job does.
type JobKind string

const (
	JobAdd     JobKind = "add"
	JobRetry   JobKind = "retry"
	JobPutBack JobKind = "put-back"
)

// JobStatus is where a job is in its run.
type JobStatus string

const (
	JobQueued    JobStatus = "queued"
	JobRunning   JobStatus = "running"
	JobParked    JobStatus = "waiting" // until WaitUntil
	JobDone      JobStatus = "done"
	JobFailed    JobStatus = "failed"
	JobCancelled JobStatus = "cancelled"
)

// Job is the work for a keep, with its persisted progress.
type Job struct {
	ID              int64
	KeepID          int64
	TitleKey        core.RatingKey
	KeepRevision    int64
	BindingRevision int64
	Batch           string // presses made together, for the progress count
	Kind            JobKind
	Status          JobStatus
	Outcome         JobOutcome
	Reason          string
	Adds            int // adds sent, against the per-press cap
	Tried           int // releases tried
	ResumeRelease   string
	WaitUntil       time.Time
	WaitingSince    time.Time
	Revision        int64
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

// Progress is a batch's persisted counts.
type Progress struct {
	Total, Finished, Adds int
}

// Store reads and writes the keep tables.
type Store struct {
	pool *sql.DB
	db   querier
	now  func() time.Time
}

// NewStore is a Store on db. now may be nil (time.Now).
func NewStore(db *sql.DB, now func() time.Time) *Store {
	if now == nil {
		now = time.Now
	}
	return &Store{pool: db, db: db, now: now}
}

func ms(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixMilli()
}

func fromMS(v int64) time.Time {
	if v == 0 {
		return time.Time{}
	}
	return time.UnixMilli(v)
}

type querier interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

const keepColumns = `id,title_key,scope,slot,profile,monitor,target_providers,revision,created_at,updated_at`

func scanKeep(row interface{ Scan(...any) error }) (Keep, error) {
	var k Keep
	var monitor, targets string
	var created, updated int64
	err := row.Scan(&k.ID, &k.TitleKey, &k.Scope, &k.Slot, &k.Profile, &monitor, &targets, &k.Revision, &created, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return Keep{}, ErrNotFound
	}
	if err != nil {
		return Keep{}, err
	}
	k.Monitor = json.RawMessage(monitor)
	if err := json.Unmarshal([]byte(targets), &k.TargetProviders); err != nil {
		return Keep{}, fmt.Errorf("keep %d: target providers: %w", k.ID, err)
	}
	k.CreatedAt, k.UpdatedAt = fromMS(created), fromMS(updated)
	return k, nil
}

func encodeKeep(k Keep) (monitor, targets string, err error) {
	monitor = "{}"
	if len(k.Monitor) > 0 {
		if !json.Valid(k.Monitor) {
			return "", "", fmt.Errorf("keep: monitor is not JSON")
		}
		monitor = string(k.Monitor)
	}
	t, err := json.Marshal(nonNil(k.TargetProviders))
	if err != nil {
		return "", "", err
	}
	return monitor, string(t), nil
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// Add takes the parent lock even on conflict. A concurrent last removal
// either waits or finishes first, in which case this inserts a new keep.
func (s *Store) Add(ctx context.Context, k Keep, r Reason) (Keep, error) {
	if k.TitleKey == 0 || !validReason(r.Reason) {
		return Keep{}, fmt.Errorf("keep: missing title or invalid reason")
	}
	if k.Scope == "" {
		k.Scope = ScopeTitle
	}
	if k.Slot == "" {
		k.Slot = AutoSlot
	}
	monitor, targets, err := encodeKeep(k)
	if err != nil {
		return Keep{}, err
	}
	now := ms(s.now())
	var out Keep
	err = s.tx(ctx, func(tx *sql.Tx) error {
		got, err := scanKeep(tx.QueryRowContext(ctx, `INSERT INTO keep_titles(title_key,scope,slot,profile,monitor,target_providers,revision,created_at,updated_at)
VALUES(?,?,?,?,?,?,0,?,?) ON CONFLICT(title_key,scope,slot) DO UPDATE SET slot=excluded.slot RETURNING `+keepColumns,
			int64(k.TitleKey), k.Scope, k.Slot, k.Profile, monitor, targets, now, now))
		if err != nil {
			return err
		}
		if got.Revision == 0 && got.Scope == ScopeTitle {
			if _, err := tx.ExecContext(ctx, `INSERT INTO keep_bindings(keep_id,title_key,revision) VALUES(?,?,0)`, got.ID, got.TitleKey); err != nil {
				return err
			}
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO keep_reasons(keep_id,reason,source,created_at) VALUES(?,?,?,?) ON CONFLICT DO NOTHING`, got.ID, r.Reason, r.Source, now)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		out = got
		if n > 0 {
			out, err = scanKeep(tx.QueryRowContext(ctx, `UPDATE keep_titles SET revision=revision+1,updated_at=? WHERE id=? RETURNING `+keepColumns, now, got.ID))
		}
		return err
	})
	return out, err
}

func (k Keep) covers(title core.RatingKey) bool {
	if k.Scope == ScopeShow {
		return title.Kind() == core.KindEpisode
	}
	return title != 0 && title == k.TitleKey
}

func validReason(reason string) bool {
	return reason == "owner" || reason == "list" || reason == "monitor"
}

// RemoveReason drops the keep with its last reason. Only its former
// holds are candidates for cleanup. Provider items are never touched.
func (s *Store) RemoveReason(ctx context.Context, id int64, r Reason) (bool, error) {
	if !validReason(r.Reason) {
		return false, fmt.Errorf("keep: unknown reason")
	}
	removed := false
	err := s.tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE keep_titles SET revision=revision WHERE id=?`, id); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `DELETE FROM keep_reasons WHERE keep_id=? AND reason=? AND source=?`, id, r.Reason, r.Source)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			return err
		}
		var left int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM keep_reasons WHERE keep_id=?`, id).Scan(&left); err != nil {
			return err
		}
		if left > 0 {
			_, err = tx.ExecContext(ctx, `UPDATE keep_titles SET revision=revision+1,updated_at=? WHERE id=?`, ms(s.now()), id)
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT DISTINCT hold_id FROM keep_bindings WHERE keep_id=? AND hold_id IS NOT NULL ORDER BY hold_id`, id)
		if err != nil {
			return err
		}
		defer rows.Close()
		var ids []int64
		for rows.Next() {
			var h int64
			if err := rows.Scan(&h); err != nil {
				return err
			}
			ids = append(ids, h)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		for _, h := range ids {
			if _, err := tx.ExecContext(ctx, `UPDATE keep_holds SET name=name WHERE id=?`, h); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM keep_titles WHERE id=?`, id); err != nil {
			return err
		}
		for _, h := range ids {
			if _, err := tx.ExecContext(ctx, `DELETE FROM keep_holds WHERE id=? AND NOT EXISTS(SELECT 1 FROM keep_bindings WHERE hold_id=?)`, h, h); err != nil {
				return err
			}
		}
		removed = true
		return nil
	})
	return removed && err == nil, err
}

// Get returns keep id.
func (s *Store) Get(ctx context.Context, id int64) (Keep, error) {
	return scanKeep(s.db.QueryRowContext(ctx, `SELECT `+keepColumns+` FROM keep_titles WHERE id=?`, id))
}

// Find returns the keep for a title, scope and slot.
func (s *Store) Find(ctx context.Context, title core.RatingKey, scope Scope, slot string) (Keep, error) {
	return scanKeep(s.db.QueryRowContext(ctx, `SELECT `+keepColumns+` FROM keep_titles WHERE title_key=? AND scope=? AND slot=?`,
		int64(title), string(scope), slot))
}

// List returns every keep, oldest first.
func (s *Store) List(ctx context.Context) ([]Keep, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+keepColumns+` FROM keep_titles ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Keep
	for rows.Next() {
		k, err := scanKeep(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

// Reasons returns why keep id is kept.
func (s *Store) Reasons(ctx context.Context, id int64) ([]Reason, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT reason,source FROM keep_reasons WHERE keep_id=? ORDER BY reason,source`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Reason
	for rows.Next() {
		var r Reason
		if err := rows.Scan(&r.Reason, &r.Source); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// Update writes k's settings if k.Revision is
// still current, and returns k with its new revision. A writer holding an
// older revision gets ErrStale.
func (s *Store) Update(ctx context.Context, k Keep) (Keep, error) {
	monitor, targets, err := encodeKeep(k)
	if err != nil {
		return Keep{}, err
	}
	now := s.now()
	res, err := s.db.ExecContext(ctx, `UPDATE keep_titles SET slot=?,profile=?,monitor=?,target_providers=?,revision=revision+1,updated_at=?
WHERE id=? AND revision=?`, k.Slot, k.Profile, monitor, targets, ms(now), k.ID, k.Revision)
	if err != nil {
		return Keep{}, err
	}
	if err := s.revisionCheck(ctx, res, `SELECT 1 FROM keep_titles WHERE id=?`, k.ID); err != nil {
		return Keep{}, err
	}
	k.Revision++
	k.UpdatedAt = fromMS(ms(now))
	return k, nil
}

// revisionCheck turns an update that matched no row into ErrStale (the row
// exists) or ErrNotFound.
func (s *Store) revisionCheck(ctx context.Context, res sql.Result, exists string, id int64) error {
	n, err := res.RowsAffected()
	if err != nil || n > 0 {
		return err
	}
	var one int
	switch err := s.db.QueryRowContext(ctx, exists, id).Scan(&one); {
	case errors.Is(err, sql.ErrNoRows):
		return ErrNotFound
	case err != nil:
		return err
	}
	return ErrStale
}

// Routes returns a hold's routes.
func (s *Store) Routes(ctx context.Context, holdID int64) ([]Route, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT hold_id,provider_id,item_id,origin,status,misses,seen_generation,seen_at,updated_at FROM keep_routes WHERE hold_id=? ORDER BY provider_id,item_id`, holdID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Route
	for rows.Next() {
		r, err := scanRoute(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func scanRoute(row interface{ Scan(...any) error }) (Route, error) {
	var r Route
	var seen, updated int64
	err := row.Scan(&r.HoldID, &r.ProviderID, &r.ItemID, &r.Origin, &r.Status, &r.Misses, &r.SeenGeneration, &seen, &updated)
	r.SeenAt, r.UpdatedAt = fromMS(seen), fromMS(updated)
	return r, err
}

// AccountRead returns an account's read bookkeeping.
func (s *Store) AccountRead(ctx context.Context, provider string) (AccountRead, error) {
	var a AccountRead
	var complete, previous, attempted, updated int64
	err := s.db.QueryRowContext(ctx, `SELECT provider_id,generation,complete_at,previous_complete_at,attempted_at,items,updated_at FROM keep_account_reads WHERE provider_id=?`, provider).
		Scan(&a.ProviderID, &a.Generation, &complete, &previous, &attempted, &a.Items, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return AccountRead{}, ErrNotFound
	}
	a.CompleteAt, a.PreviousCompleteAt, a.AttemptedAt, a.UpdatedAt = fromMS(complete), fromMS(previous), fromMS(attempted), fromMS(updated)
	return a, err
}

const jobColumns = `id,keep_id,title_key,keep_revision,binding_revision,batch,kind,status,outcome,reason,adds,tried,resume_release,wait_until,waiting_since,revision,created_at,updated_at`

func scanJob(row interface{ Scan(...any) error }) (Job, error) {
	var j Job
	var until, since, created, updated int64
	err := row.Scan(&j.ID, &j.KeepID, &j.TitleKey, &j.KeepRevision, &j.BindingRevision, &j.Batch, &j.Kind, &j.Status, &j.Outcome, &j.Reason, &j.Adds, &j.Tried, &j.ResumeRelease, &until, &since, &j.Revision, &created, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return Job{}, ErrNotFound
	}
	j.WaitUntil, j.WaitingSince, j.CreatedAt, j.UpdatedAt = fromMS(until), fromMS(since), fromMS(created), fromMS(updated)
	return j, err
}

// AddJob queues j and returns it with its id and first revision.
func (s *Store) AddJob(ctx context.Context, j Job) (Job, error) {
	if j.Status == "" {
		j.Status = JobQueued
	}
	if err := validateJob(j); err != nil {
		return Job{}, err
	}
	now := ms(s.now())
	var out Job
	err := s.tx(ctx, func(tx *sql.Tx) error {
		k, err := lockKeep(ctx, tx, j.KeepID)
		if err != nil {
			return err
		}
		if j.TitleKey == 0 && k.Scope == ScopeTitle {
			j.TitleKey = k.TitleKey
		}
		if !k.covers(j.TitleKey) {
			return fmt.Errorf("keep: invalid job title")
		}
		var revision int64
		err = tx.QueryRowContext(ctx, `INSERT INTO keep_bindings(keep_id,title_key) VALUES(?,?) ON CONFLICT(keep_id,title_key) DO UPDATE SET title_key=excluded.title_key RETURNING revision`, j.KeepID, j.TitleKey).Scan(&revision)
		if err != nil {
			return err
		}
		out, err = scanJob(tx.QueryRowContext(ctx, `INSERT INTO keep_jobs(keep_id,title_key,keep_revision,binding_revision,batch,kind,status,outcome,reason,adds,tried,resume_release,wait_until,waiting_since,revision,created_at,updated_at)
VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,1,?,?) RETURNING `+jobColumns,
			j.KeepID, j.TitleKey, k.Revision, revision, j.Batch, j.Kind, j.Status, j.Outcome, j.Reason, j.Adds, j.Tried, j.ResumeRelease, ms(j.WaitUntil), ms(j.WaitingSince), now, now))
		return err
	})
	return out, err
}

func validateJob(j Job) error {
	if !slices.Contains([]JobKind{JobAdd, JobRetry, JobPutBack}, j.Kind) || !slices.Contains(jobOutcomes, j.Outcome) || j.Reason != "" && !slices.Contains(needNames[1:], j.Reason) {
		return fmt.Errorf("keep: invalid job kind, outcome or reason")
	}
	return nil
}

// Job returns job id.
func (s *Store) Job(ctx context.Context, id int64) (Job, error) {
	return scanJob(s.db.QueryRowContext(ctx, `SELECT `+jobColumns+` FROM keep_jobs WHERE id=?`, id))
}

// UpdateJob writes j's progress if j.Revision is still current and returns
// j with its new revision; an older revision gets ErrStale.
func (s *Store) UpdateJob(ctx context.Context, j Job) (Job, error) {
	if err := validateJob(j); err != nil {
		return Job{}, err
	}
	now := s.now()
	res, err := s.db.ExecContext(ctx, `UPDATE keep_jobs SET status=?,outcome=?,reason=?,adds=?,tried=?,resume_release=?,wait_until=?,waiting_since=?,revision=revision+1,updated_at=?
WHERE id=? AND revision=?`, string(j.Status), string(j.Outcome), j.Reason, j.Adds, j.Tried, j.ResumeRelease, ms(j.WaitUntil), ms(j.WaitingSince), ms(now), j.ID, j.Revision)
	if err != nil {
		return Job{}, err
	}
	if err := s.revisionCheck(ctx, res, `SELECT 1 FROM keep_jobs WHERE id=?`, j.ID); err != nil {
		return Job{}, err
	}
	j.Revision++
	j.UpdatedAt = fromMS(ms(now))
	return j, nil
}

// Jobs returns a keep's jobs, oldest first.
func (s *Store) Jobs(ctx context.Context, keepID int64) ([]Job, error) {
	return s.jobs(ctx, `SELECT `+jobColumns+` FROM keep_jobs WHERE keep_id=? ORDER BY id`, keepID)
}

// DueJobs returns up to limit jobs ready to run at now: queued ones, and
// waiting ones whose wait is over (a running job left by a restart is
// queued again first, by Requeue), oldest first.
func (s *Store) DueJobs(ctx context.Context, now time.Time, limit int) ([]Job, error) {
	return s.jobs(ctx, `SELECT `+jobColumns+` FROM keep_jobs WHERE status='queued' OR (status='waiting' AND wait_until<=?) ORDER BY id LIMIT ?`, ms(now), limit)
}

// Requeue puts jobs a stopped process left running back in the queue, and
// reports how many.
func (s *Store) Requeue(ctx context.Context) (int, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE keep_jobs SET status='queued',revision=revision+1,updated_at=? WHERE status='running'`, ms(s.now()))
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	return int(n), err
}

func (s *Store) jobs(ctx context.Context, query string, args ...any) ([]Job, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Job
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

// BatchProgress is a batch's counts: jobs, jobs finished (done, failed or
// cancelled) and adds sent.
func (s *Store) BatchProgress(ctx context.Context, batch string) (Progress, error) {
	var p Progress
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*),
 COALESCE(SUM(CASE WHEN status IN ('done','failed','cancelled') THEN 1 ELSE 0 END),0),
 COALESCE(SUM(adds),0) FROM keep_jobs WHERE batch=?`, batch).Scan(&p.Total, &p.Finished, &p.Adds)
	return p, err
}

func (s *Store) tx(ctx context.Context, fn func(*sql.Tx) error) error {
	if tx, ok := s.db.(*sql.Tx); ok {
		return fn(tx)
	}
	tx, err := s.pool.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// WithTx uses the caller's transaction for all reads and writes. The caller
// must roll back on any error, including ErrStale.
func (s *Store) WithTx(tx *sql.Tx) *Store { return &Store{db: tx, now: s.now} }

func lockKeep(ctx context.Context, tx *sql.Tx, id int64) (Keep, error) {
	return scanKeep(tx.QueryRowContext(ctx, `UPDATE keep_titles SET revision=revision WHERE id=? RETURNING `+keepColumns, id))
}
