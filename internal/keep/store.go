package keep

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
	"github.com/jackc/pgx/v5/pgconn"
	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

var (
	// ErrNotFound is a keep, job or account read that does not exist.
	ErrNotFound = errors.New("keep: not found")
	// ErrStale is a write based on a revision another writer replaced.
	ErrStale = errors.New("keep: changed since it was read")
	// ErrAlreadyKept is an Add with settings that differ from the saved keep.
	ErrAlreadyKept = errors.New("keep: title is already kept with different settings")
	// ErrSlotConflict is an Update to a slot already used by this title and scope.
	ErrSlotConflict = errors.New("keep: title is already kept in that slot")
)

// Scope is what a keep covers.
type Scope string

const (
	ScopeTitle Scope = "title" // one film or episode
	ScopeShow  Scope = "show"  // a whole show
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
	Size       int64
	Selections []Selection
	VaultKey   string
	Name       string
	CreatedAt  time.Time
	VerifiedAt time.Time
}

// BoundBy is what made a hold a keep's current choice.
type BoundBy string

const (
	BoundByAdd      BoundBy = "add"      // a verified add at keep time
	BoundByPick     BoundBy = "pick"     // an interactive choice, distinct from a strict pin
	BoundByMatch    BoundBy = "match"    // an item already on an account
	BoundByDelivery BoundBy = "delivery" // it played
)

// Binding is a keep's current hold for one title: the kept title, or an
// episode of a kept show.
type Binding struct {
	KeepID          int64
	TitleKey        core.RatingKey
	HoldID          int64 // zero while unbound
	KeepRevision    int64
	Revision        int64
	HistoryRevision int64
	RecentLosses    []time.Time
	PutBacks        int
	FilePath        string
	FileSize        int64
	BoundBy         BoundBy
	BoundAt         time.Time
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
	AccountFP      string
	Selection      Selection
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
	AccountFP          string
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
	Adds            int // adds sent, against the per-job cap
	Tried           int // releases tried
	Attempts        []Attempt
	RetryAt         time.Time
	OwnerNode       string
	LeaseUntil      time.Time
	ResumeRelease   string
	WaitUntil       time.Time
	WaitingSince    time.Time
	// Coverage names the Keep source refusals the last verdict was reached
	// under (core.ValidKeepCoverage); empty when the search missed none.
	Coverage  string
	Revision  int64
	CreatedAt time.Time
	UpdatedAt time.Time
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

// DatabaseTime is the shared clock for lease deadlines and inventory reads.
func (s *Store) DatabaseTime(ctx context.Context) (time.Time, error) {
	n, err := store.ClockMillis(ctx, store.DialectOf(s.pool), s.db)
	return fromMS(n), err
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
// ErrAlreadyKept is returned before adding a reason if the settings differ.
func (s *Store) Add(ctx context.Context, k Keep, r Reason) (Keep, error) {
	return s.add(ctx, k, r, "")
}

// A nonempty batch is a Keep press. Its settings are defaults for creation,
// and it schedules work only when we create the title row.
func (s *Store) add(ctx context.Context, k Keep, r Reason, batch string) (Keep, error) {
	if k.TitleKey == 0 || !validReason(r.Reason) {
		return Keep{}, fmt.Errorf("keep: missing title or invalid reason")
	}
	if k.Scope == "" {
		k.Scope = ScopeTitle
	}
	switch kind := k.TitleKey.Kind(); k.Scope {
	case ScopeTitle:
		if kind != core.KindMovie && kind != core.KindEpisode {
			return Keep{}, fmt.Errorf("keep: expected a film or episode")
		}
	case ScopeShow:
		if kind != core.KindShow {
			return Keep{}, fmt.Errorf("keep: expected a show")
		}
	default:
		return Keep{}, fmt.Errorf("keep: invalid scope")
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
VALUES(?,?,?,?,?,?,1,?,?) ON CONFLICT(title_key,scope,slot) DO UPDATE SET slot=excluded.slot RETURNING `+keepColumns,
			int64(k.TitleKey), k.Scope, k.Slot, k.Profile, monitor, targets, now, now))
		if err != nil {
			return err
		}
		if batch == "" && (got.Profile != k.Profile || !sameMonitor(got.Monitor, monitor) || !slices.Equal(got.TargetProviders, k.TargetProviders)) {
			return ErrAlreadyKept
		}
		if got.Scope == ScopeTitle {
			res, err := tx.ExecContext(ctx, `INSERT INTO keep_bindings(keep_id,title_key) VALUES(?,?) ON CONFLICT DO NOTHING`, got.ID, got.TitleKey)
			if err != nil {
				return err
			}
			n, err := res.RowsAffected()
			if err != nil {
				return err
			}
			if n > 0 && batch != "" {
				if _, err := s.WithTx(tx).AddJob(ctx, Job{KeepID: got.ID, Kind: JobAdd, Batch: batch}); err != nil {
					return err
				}
			}
		}
		out = got
		return insertReason(ctx, tx, got.ID, r, now)
	})
	return out, err
}

func sameMonitor(saved json.RawMessage, requested string) bool {
	var savedJSON, requestedJSON bytes.Buffer
	if json.Compact(&savedJSON, saved) != nil || json.Compact(&requestedJSON, []byte(requested)) != nil {
		return false
	}
	return bytes.Equal(savedJSON.Bytes(), requestedJSON.Bytes())
}

// A second principal needs no profile lookup. Lock the same parent as
// RemoveReason, so a concurrent last removal cannot strand this reason.
func (s *Store) addExisting(ctx context.Context, k Keep, r Reason) (Keep, error) {
	var existing Keep
	err := s.tx(ctx, func(tx *sql.Tx) error {
		var err error
		existing, err = scanKeep(tx.QueryRowContext(ctx, `UPDATE keep_titles SET revision=revision
 WHERE title_key=? AND scope=? AND slot=? RETURNING `+keepColumns, k.TitleKey, k.Scope, k.Slot))
		if err != nil {
			return err
		}
		return insertReason(ctx, tx, existing.ID, r, ms(s.now()))
	})
	return existing, err
}

func insertReason(ctx context.Context, tx *sql.Tx, id int64, r Reason, now int64) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO keep_reasons(keep_id,reason,source,created_at) VALUES(?,?,?,?) ON CONFLICT DO NOTHING`, id, r.Reason, r.Source, now)
	return err
}

func (k Keep) covers(title core.RatingKey) bool {
	if k.Scope == ScopeShow {
		// Allocated keys do not encode ancestry. The caller must verify
		// those relationships against the catalogue.
		return k.TitleKey.Kind() == core.KindShow && title.Kind() == core.KindEpisode &&
			(title.Allocated() || k.TitleKey.Allocated() || title.TMDB() == k.TitleKey.TMDB())
	}
	return title != 0 && title == k.TitleKey
}

func validReason(reason string) bool {
	return reason == "owner" || reason == "list" || reason == "monitor" || reason == "request"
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
			return nil
		}
		// Lock the rows the cascade will visit before locking any hold.
		if store.DialectOf(s.pool) == store.Postgres {
			if _, err := tx.ExecContext(ctx, `SELECT id FROM keep_jobs WHERE keep_id=? ORDER BY id FOR UPDATE`, id); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `SELECT title_key FROM keep_bindings WHERE keep_id=? ORDER BY title_key FOR UPDATE`, id); err != nil {
				return err
			}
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
			if err := removeUnused(ctx, tx, h); err != nil {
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
	if k.Slot == "" {
		return Keep{}, fmt.Errorf("keep: empty slot")
	}
	monitor, targets, err := encodeKeep(k)
	if err != nil {
		return Keep{}, err
	}
	now := s.now()
	res, err := s.db.ExecContext(ctx, `UPDATE keep_titles SET slot=?,profile=?,monitor=?,target_providers=?,revision=revision+1,updated_at=?
WHERE id=? AND revision=?`, k.Slot, k.Profile, monitor, targets, ms(now), k.ID, k.Revision)
	if err != nil {
		var pgErr *pgconn.PgError
		var sqliteErr *sqlite.Error
		// Slot is the only part of a unique key this statement can change.
		if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "keep_titles_title_key_scope_slot_key" ||
			errors.As(err, &sqliteErr) && sqliteErr.Code() == sqlite3.SQLITE_CONSTRAINT_UNIQUE {
			return Keep{}, ErrSlotConflict
		}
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

// Routes returns only the current accounts' routes for deriving title state.
func (s *Store) Routes(ctx context.Context, holdID int64, accounts map[string]string) ([]Route, error) {
	all, err := s.AllRoutes(ctx, holdID)
	if err != nil {
		return nil, err
	}
	current := all[:0]
	for _, r := range all {
		if accounts[r.ProviderID] == r.AccountFP {
			current = append(current, r)
		}
	}
	return current, nil
}

// AllRoutes includes former accounts for inventory and backup.
func (s *Store) AllRoutes(ctx context.Context, holdID int64) ([]Route, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT hold_id,provider_id,account_fp,selection,item_id,origin,status,misses,seen_generation,seen_at,updated_at FROM keep_routes WHERE hold_id=? ORDER BY provider_id,account_fp,item_id`, holdID)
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
	var selection string
	err := row.Scan(&r.HoldID, &r.ProviderID, &r.AccountFP, &selection, &r.ItemID, &r.Origin, &r.Status, &r.Misses, &r.SeenGeneration, &seen, &updated)
	if err == nil {
		err = json.Unmarshal([]byte(selection), &r.Selection)
	}
	r.SeenAt, r.UpdatedAt = fromMS(seen), fromMS(updated)
	return r, err
}

// AccountRead returns an account's read bookkeeping.
func (s *Store) AccountRead(ctx context.Context, provider, fp string) (AccountRead, error) {
	var a AccountRead
	var complete, previous, attempted, updated int64
	err := s.db.QueryRowContext(ctx, `SELECT provider_id,account_fp,generation,complete_at,previous_complete_at,attempted_at,items,updated_at FROM keep_account_reads WHERE provider_id=? AND account_fp=?`, provider, fp).
		Scan(&a.ProviderID, &a.AccountFP, &a.Generation, &complete, &previous, &attempted, &a.Items, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return AccountRead{}, ErrNotFound
	}
	a.CompleteAt, a.PreviousCompleteAt, a.AttemptedAt, a.UpdatedAt = fromMS(complete), fromMS(previous), fromMS(attempted), fromMS(updated)
	return a, err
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
// must roll back on error except for a spent add refused by Publish.
func (s *Store) WithTx(tx *sql.Tx) *Store { return &Store{pool: s.pool, db: tx, now: s.now} }

func lockKeep(ctx context.Context, tx *sql.Tx, id int64) (Keep, error) {
	return scanKeep(tx.QueryRowContext(ctx, `UPDATE keep_titles SET revision=revision WHERE id=? RETURNING `+keepColumns, id))
}
