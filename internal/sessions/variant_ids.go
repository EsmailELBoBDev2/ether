package sessions

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/partids"
	"github.com/braedonsaunders/ether/internal/store"
)

func init() {
	store.Register("variants", 1, `
CREATE TABLE variants_ids (
  media_id INTEGER PRIMARY KEY,
  rating_key INTEGER NOT NULL,
  release_id TEXT NOT NULL
);
CREATE UNIQUE INDEX variants_ids_pair ON variants_ids(rating_key, release_id);`)
}

const (
	variantIDBase  = frontend.VariantIDBase
	variantIDSpace = frontend.VariantIDSpace

	maxVariantIDs = 200_000
)

// ---------------------------------------------------------------------------
// Variant Media/Part ids

// variantEntry is a registry id's mapping and its last_seen as last read
// or touched (Unix seconds; see variants_retention.go).
type variantEntry struct {
	ref  VariantRef
	seen int64
}

type VariantIDs struct {
	mu     sync.Mutex
	db     *sql.DB
	byID   map[int64]variantEntry
	byPair map[VariantRef]int64
	// pending holds ids whose last_seen write is queued for the flusher.
	pending        map[int64]VariantRef
	pendingFresh   map[VariantRef]int64
	admissions     map[VariantRef]struct{}
	admissionReady chan struct{}
	admissionWake  chan struct{}
	deferAdmission bool
	flushMu        sync.Mutex
	now            func() time.Time
}

func NewVariantIDs(db *sql.DB, now func() time.Time) *VariantIDs {
	if now == nil {
		now = time.Now
	}
	r := &VariantIDs{db: db, byID: map[int64]variantEntry{}, byPair: map[VariantRef]int64{}, pending: map[int64]VariantRef{}, now: now}
	if db != nil && store.DialectOf(db) == store.Postgres {
		r.admissions = make(map[VariantRef]struct{})
		r.admissionReady = make(chan struct{})
		r.admissionWake = make(chan struct{}, 1)
	}
	return r
}

// Standalone SQLite has a single server owner. It can reserve a stable
// mapping locally after checking durable and pending collisions.
func newPlaybackVariantIDs(db *sql.DB, now func() time.Time) *VariantIDs {
	r := NewVariantIDs(db, now)
	r.deferAdmission = db != nil && store.DialectOf(db) == store.SQLite
	if r.deferAdmission {
		r.pendingFresh = make(map[VariantRef]int64)
	}
	return r
}

// Persisted mappings are fetched by indexed key on demand. Browsing one
// page must never load the registry for the entire library.
func (r *VariantIDs) loadIDLocked(id int64) {
	if _, ok := r.byID[id]; ok || r.db == nil {
		return
	}
	if ref, ok := r.pending[id]; ok {
		r.cacheLocked(id, variantEntry{ref: ref, seen: r.now().Unix()})
		return
	}
	var rk, seen int64
	var release string
	if err := r.db.QueryRow(`SELECT rating_key,release_id,last_seen FROM variants_ids WHERE media_id=?`, id).Scan(&rk, &release, &seen); err == nil {
		ref := VariantRef{Key: core.RatingKey(rk), ReleaseID: release}
		r.cacheLocked(id, variantEntry{ref: ref, seen: seen})
	}
}

// VariantHash lives in internal/frontend (host_sessions_experience.go).
var VariantHash = frontend.VariantHash

// cacheLocked bounds both indexes, including when a reverse lookup loads an
// entry. Pending touches retain their own references across generations.
func (r *VariantIDs) cacheLocked(id int64, entry variantEntry) {
	if len(r.byID) >= maxVariantIDs {
		r.byID = make(map[int64]variantEntry)
		r.byPair = make(map[VariantRef]int64)
	}
	if old, ok := r.byID[id]; ok && old.ref != entry.ref {
		delete(r.byPair, old.ref)
	}
	if old, ok := r.byPair[entry.ref]; ok && old != id {
		delete(r.byID, old)
	}
	r.byID[id] = entry
	r.byPair[entry.ref] = id
}

func nextVariantID(id int64) int64 {
	if id >= variantIDBase+variantIDSpace {
		return variantIDBase + 1
	}
	return id + 1
}

// IDFor returns the stable Media/Part id of a non-Auto variant, or zero
// when the durable registry is unavailable.
func (r *VariantIDs) IDFor(key core.RatingKey, releaseID string) int64 {
	ref := VariantRef{Key: key, ReleaseID: releaseID}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ids, err := r.idsFor(ctx, []VariantRef{ref}, true)
	if err != nil || r.Flush(ctx) != nil {
		return 0
	}
	return ids[ref]
}

// ReadIDs resolves published release bindings and fixed configured slots.
func (r *VariantIDs) ReadIDs(ctx context.Context, refs []VariantRef) (map[VariantRef]int64, error) {
	if len(refs) == 0 {
		return nil, nil
	}
	if r.db == nil {
		return r.idsFor(ctx, refs, false)
	}
	out, err := r.configuredParts(ctx, refs)
	if err != nil {
		return nil, err
	}
	if err := r.readStoredReleases(ctx, refs, out); err != nil {
		return nil, err
	}
	// Prefer already-issued IDs, including retired bindings, so a client
	// that keeps a Media ID can still match the row in a fresh menu.
	if err := r.readPairs(ctx, refs, func(id int64, entry variantEntry) {
		out[entry.ref] = id
	}); err != nil {
		return nil, err
	}
	return out, nil
}

func (r *VariantIDs) IDsFor(ctx context.Context, refs []VariantRef) (map[VariantRef]int64, error) {
	if r.db == nil {
		return r.idsFor(ctx, refs, false)
	}
	known, err := r.ReadIDs(ctx, refs)
	if err != nil {
		return nil, err
	}
	if len(known) == len(refs) {
		return known, nil
	}
	missing := make([]VariantRef, 0, len(refs)-len(known))
	for _, ref := range refs {
		if _, ok := known[ref]; !ok {
			missing = append(missing, ref)
		}
	}
	if len(missing) == 0 {
		return known, nil
	}
	ids, err := r.releaseIDsFor(ctx, missing)
	if err != nil {
		return nil, err
	}
	maps.Copy(known, ids)
	return known, nil
}

func (r *VariantIDs) releaseIDsFor(ctx context.Context, refs []VariantRef) (map[VariantRef]int64, error) {
	if r.admissions == nil {
		return r.idsFor(ctx, refs, false)
	}
	if core.DetailEnrichment(ctx) {
		if !r.mu.TryLock() {
			return nil, core.ErrNotAvailable
		}
	} else {
		r.mu.Lock()
	}
	ready := r.admissionReady
	r.mu.Unlock()
	ids, err := r.idsFor(ctx, refs, false)
	if !errors.Is(err, core.ErrPreparing) {
		return ids, err
	}
	wait, cancel := context.WithTimeout(ctx, variantWriteTimeout)
	defer cancel()
	select {
	case <-wait.Done():
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return nil, core.ErrPreparing
	case <-ready:
		return r.idsFor(wait, refs, false)
	}
}

func (r *VariantIDs) idsFor(ctx context.Context, refs []VariantRef, admitting bool) (map[VariantRef]int64, error) {
	if core.DetailEnrichment(ctx) {
		// A different request can hold the allocation lock through a DB write.
		// An optional shelf can be omitted when the registry is busy.
		if !r.mu.TryLock() {
			return nil, core.ErrNotAvailable
		}
	} else {
		r.mu.Lock()
	}
	defer r.mu.Unlock()
	out := make(map[VariantRef]int64, len(refs))
	if r.db == nil {
		for _, ref := range refs {
			if _, ok := out[ref]; ok {
				continue
			}
			id, ok := r.byPair[ref]
			if !ok {
				id = VariantHash(ref.Key, ref.ReleaseID)
				for {
					if _, occupied := r.byID[id]; !occupied {
						break
					}
					id = nextVariantID(id)
				}
				r.cacheLocked(id, variantEntry{ref: ref})
			}
			out[ref] = id
		}
		return out, nil
	}
	missing := make(map[VariantRef]int64)
	for _, ref := range refs {
		if id, ok := r.byPair[ref]; ok {
			out[ref] = id
			if admitting {
				r.touchLocked(id)
			}
		} else if id, ok := r.pendingFresh[ref]; ok {
			out[ref] = id
		} else {
			missing[ref] = VariantHash(ref.Key, ref.ReleaseID)
		}
	}
	if !admitting && r.admissions != nil && len(missing) > 0 {
		if err := r.readPairs(ctx, slices.Collect(maps.Keys(missing)), func(id int64, e variantEntry) {
			r.cacheLocked(id, e)
			out[e.ref] = id
			delete(missing, e.ref)
		}); err != nil {
			return nil, err
		}
		if len(missing) != 0 {
			for ref := range missing {
				if len(r.admissions) >= maxVariantTouches {
					break
				}
				r.admissions[ref] = struct{}{}
			}
			select {
			case r.admissionWake <- struct{}{}:
			default:
			}
			// A bare numeric Part ID must resolve on every node as soon
			// as Plex receives it. Publish only the committed mapping.
			return nil, core.ErrPreparing
		}
	}
	if admitting {
		for ref := range out {
			delete(r.admissions, ref)
		}
	}
	for len(missing) > 0 {
		batch := make([]VariantRef, 0, variantTouchChunk)
		for ref := range missing {
			batch = append(batch, ref)
			if len(batch) == cap(batch) {
				break
			}
		}
		read := func() error {
			return r.readPairs(ctx, batch, func(id int64, e variantEntry) {
				r.cacheLocked(id, e)
				out[e.ref] = id
				delete(missing, e.ref)
				if admitting {
					r.touchLocked(id)
					delete(r.admissions, e.ref)
				}
			})
		}
		if err := read(); err != nil {
			return nil, err
		}
		args := make([]any, 0, 4*len(batch))
		pending := batch[:0]
		seen := r.now().Unix()
		for _, ref := range batch {
			if id, ok := missing[ref]; ok {
				args = append(args, id, int64(ref.Key), ref.ReleaseID, seen)
				pending = append(pending, ref)
			}
		}
		batch = pending
		if len(batch) == 0 {
			continue
		}
		if r.deferAdmission && !admitting {
			occupied, err := r.variantIDOccupancy(ctx, batch, missing)
			if err != nil {
				return nil, err
			}
			for _, ref := range batch {
				id := missing[ref]
				if _, pending := r.pending[id]; pending || occupied[id] {
					// Resolve collisions in the next batched occupancy read.
					missing[ref] = nextVariantID(id)
					continue
				}
				if len(r.pending) >= maxVariantTouches {
					return nil, core.ErrPreparing
				}
				r.pending[id] = ref
				r.pendingFresh[ref] = id
				r.cacheLocked(id, variantEntry{ref: ref, seen: seen})
				out[ref] = id
				delete(missing, ref)
			}
			continue
		}
		values := strings.TrimSuffix(strings.Repeat("(?,?,?,?),", len(batch)), ",")
		inserted, err := r.db.ExecContext(ctx, `INSERT INTO variants_ids(media_id,rating_key,release_id,last_seen) VALUES `+values+` ON CONFLICT DO NOTHING`, args...)
		if err != nil {
			return nil, err
		}
		if n, err := inserted.RowsAffected(); err == nil && n == int64(len(batch)) {
			// Every proposed mapping was inserted. Look up the durable winner
			// only if a concurrent writer or an ID collision rejected a row.
			for _, ref := range batch {
				id := missing[ref]
				r.cacheLocked(id, variantEntry{ref: ref, seen: seen})
				out[ref] = id
				delete(missing, ref)
				if admitting {
					delete(r.admissions, ref)
				}
			}
			continue
		}
		if err := read(); err != nil {
			return nil, err
		}
		for _, ref := range batch {
			if id, ok := missing[ref]; ok {
				missing[ref] = nextVariantID(id)
			}
		}
	}
	return out, nil
}

// variantIDOccupancy checks the first candidate for every new pair in one
// indexed read. Only hash collisions need a lookup for a later candidate.
func (r *VariantIDs) variantIDOccupancy(ctx context.Context, refs []VariantRef, missing map[VariantRef]int64) (map[int64]bool, error) {
	occupied := make(map[int64]bool, len(refs))
	args := make([]any, 0, len(refs))
	for _, ref := range refs {
		id := missing[ref]
		if _, seen := occupied[id]; !seen {
			occupied[id] = false
			args = append(args, id)
		}
	}
	rows, err := r.db.QueryContext(ctx, `SELECT media_id FROM variants_ids WHERE media_id IN (`+store.Placeholders(len(args))+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		occupied[id] = true
	}
	return occupied, rows.Err()
}

func (r *VariantIDs) readPairs(ctx context.Context, refs []VariantRef, visit func(int64, variantEntry)) error {
	if len(refs) == 0 {
		return nil
	}
	rows, err := r.queryPairs(ctx, refs, `SELECT v.media_id,v.rating_key,v.release_id,v.last_seen FROM wanted w
		JOIN variants_ids v ON v.rating_key=w.rating_key AND v.release_id=w.release_id`)
	if err != nil {
		return fmt.Errorf("read variant IDs: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var e variantEntry
		if err := rows.Scan(&id, &e.ref.Key, &e.ref.ReleaseID, &e.seen); err != nil {
			return err
		}
		visit(id, e)
	}
	return rows.Err()
}

func (r *VariantIDs) readStoredReleases(ctx context.Context, refs []VariantRef, out map[VariantRef]int64) error {
	raw := make([]VariantRef, 0, len(refs))
	aliases := make(map[VariantRef][]VariantRef)
	for _, ref := range refs {
		if core.IsExplicitVersionSlotSelector(ref.ReleaseID) {
			continue
		}
		key := VariantRef{Key: ref.Key, ReleaseID: strings.TrimPrefix(ref.ReleaseID, partids.ReleaseChoicePrefix)}
		if _, ok := aliases[key]; !ok {
			raw = append(raw, key)
		}
		aliases[key] = append(aliases[key], ref)
	}
	if len(raw) == 0 {
		return nil
	}
	rows, err := r.queryPairs(ctx, raw, `SELECT v.id,v.rating_key,v.release_id FROM wanted w
		JOIN plex_release_parts v ON v.rating_key=w.rating_key AND v.release_id=w.release_id`)
	if err != nil {
		return fmt.Errorf("read stored release Parts: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var key VariantRef
		if err := rows.Scan(&id, &key.Key, &key.ReleaseID); err != nil {
			return err
		}
		for _, ref := range aliases[key] {
			if part := partids.EncodeRelease(id, ref.ReleaseID != key.ReleaseID); part != 0 {
				out[ref] = part
			}
		}
	}
	return rows.Err()
}

// queryPairs builds a bounded indexed join using one parameter on both stores.
func (r *VariantIDs) queryPairs(ctx context.Context, refs []VariantRef, query string) (*sql.Rows, error) {
	type pair struct {
		Key     int64  `json:"rating_key"`
		Release string `json:"release_id"`
	}
	keys := make([]pair, len(refs))
	for i, ref := range refs {
		keys[i] = pair{Key: int64(ref.Key), Release: ref.ReleaseID}
	}
	encoded, err := json.Marshal(keys)
	if err != nil {
		return nil, err
	}
	requested := `SELECT CAST(json_extract(value,'$.rating_key') AS BIGINT),json_extract(value,'$.release_id') FROM json_each(?)`
	if store.DialectOf(r.db) == store.Postgres {
		requested = `SELECT rating_key,release_id FROM jsonb_to_recordset(CAST(? AS JSONB)) AS k(rating_key BIGINT,release_id TEXT)`
	}
	return r.db.QueryContext(ctx, `WITH wanted(rating_key,release_id) AS (`+requested+`) `+query, string(encoded))
}

func (r *VariantIDs) Lookup(id int64) (VariantRef, bool) {
	if partids.IsReleasePart(id) {
		ctx, cancel := context.WithTimeout(context.Background(), variantWriteTimeout)
		defer cancel()
		key, release, ok := partids.LookupRelease(ctx, r.db, id)
		return VariantRef{Key: key, ReleaseID: release}, ok
	}
	if core.IsConfiguredVersionPartID(id) {
		return configuredPartRef(r.db, id)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.loadIDLocked(id)
	e, ok := r.byID[id]
	return e.ref, ok
}

type VariantRef = frontend.VariantRef
