package resolver

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/lifecycle"
	"github.com/braedonsaunders/ether/internal/store"
)

// A title's release set is what a positional (Plex) version list is built
// from (positional_menu.go). It is the union of every completed search for
// the title: each search adds the releases it found that the set does not
// hold yet, and nothing ever leaves it on its own. A release that stops
// appearing in a search (indexers cap their answers, newest first), fails a
// health check or is probed and found wrong keeps its place: playing it
// fails over to an equivalent copy, or says the version is unavailable.
//
// The set is written in the background when a search completes, never on a
// read, and read back after a restart or once the search cache expires, so a
// list does not shrink or go cold then. It holds at most maxReleaseSetMembers
// releases: once full, later releases are not added (Auto still presents
// them), so no listed row ever moves to make room. The owner's Forget clears
// it with the rest of the title's search state.
func init() {
	store.Register("resolver", 27, `CREATE TABLE resolver_release_set (
		rating_key INTEGER NOT NULL,
		member TEXT NOT NULL,
		batch INTEGER NOT NULL,
		seq INTEGER NOT NULL,
		release_json TEXT NOT NULL,
		PRIMARY KEY (rating_key, member)
	);`)
}

const (
	// maxReleaseSetMembers bounds one title's release set, its rows read
	// and the releases a list ranks.
	maxReleaseSetMembers = 500
	// maxReleaseSetTitles bounds the sets held in memory; a set with a
	// write still queued is never dropped.
	maxReleaseSetTitles = 1024
)

// releaseSetMember is one release of a title's set. rel is its descriptor
// as stored (what a restart reads back), which is what a list ranks; full
// is the release as this process's search found it, when it did, which a
// listed row offers (it may carry fields the stored form omits).
type releaseSetMember struct {
	key   string
	batch int
	rel   core.Release
	full  *core.Release
}

type releaseSet struct {
	members  []releaseSetMember
	index    map[string]int
	batches  int
	revision uint64
	// persisted counts the members (a prefix) the database holds; queued
	// marks a write job in the bookkeeping queue. A set with members still
	// to write is never dropped from memory, and each write job writes
	// every member not yet stored, so a write that fails or is displaced
	// is completed by the next one.
	persisted int
	queued    bool
}

// unwritten reports members the database does not hold yet.
func (set *releaseSet) unwritten() bool {
	return set.persisted < len(set.members) || set.queued
}

type releaseSetState struct {
	mu   sync.Mutex
	sets map[core.RatingKey]*releaseSet
	// loading names the sets a background read is filling (fillReleaseSets).
	loading map[core.RatingKey]bool
	filling bool
	reads   lifecycle.Activity
}

var releaseSetRevisions atomic.Uint64

// releaseSetMemberKey names a release of the set. A release's ID is stable
// (its indexer and GUID); facts learned later (an info hash, a file list)
// do not make it another member.
func releaseSetMemberKey(r core.Release) string {
	return r.ID
}

// storedReleaseSetDescriptor is r as the set stores it: its descriptor only,
// without verdicts a later check wrote onto it.
func storedReleaseSetDescriptor(r core.Release) (core.Release, []byte, bool) {
	r.RuntimeRejection, r.RuntimeRejectionDuration = "", 0
	r.Score = 0
	data, err := json.Marshal(r)
	if err != nil {
		return core.Release{}, nil, false
	}
	var out core.Release
	if json.Unmarshal(data, &out) != nil {
		return core.Release{}, nil, false
	}
	return out, data, true
}

// releaseSetFor returns the title's set, reading it from the database when
// this process does not hold it. ok is false when the set is unknown: no
// search for the title has completed with results here or on another node.
func (s *Service) releaseSetFor(ctx context.Context, key core.RatingKey) ([]releaseSetMember, uint64, bool) {
	if s == nil || key == 0 {
		return nil, 0, false
	}
	s.relSets.mu.Lock()
	if set := s.relSets.sets[key]; set != nil {
		members, rev := slices.Clone(set.members), set.revision
		s.relSets.mu.Unlock()
		return members, rev, len(members) > 0
	}
	s.relSets.mu.Unlock()
	set := s.loadReleaseSet(ctx, key)
	if set == nil {
		return nil, 0, false
	}
	s.relSets.mu.Lock()
	defer s.relSets.mu.Unlock()
	if cur := s.relSets.sets[key]; cur != nil {
		// A search completed while this read loaded the rows.
		return slices.Clone(cur.members), cur.revision, len(cur.members) > 0
	}
	s.keepReleaseSetLocked(key, set)
	return slices.Clone(set.members), set.revision, len(set.members) > 0
}

func (s *Service) keepReleaseSetLocked(key core.RatingKey, set *releaseSet) {
	if s.relSets.sets == nil {
		s.relSets.sets = make(map[core.RatingKey]*releaseSet)
	}
	if len(s.relSets.sets) >= maxReleaseSetTitles {
		for k, v := range s.relSets.sets {
			if !v.unwritten() {
				delete(s.relSets.sets, k)
				if len(s.relSets.sets) < maxReleaseSetTitles/2 {
					break
				}
			}
		}
	}
	s.relSets.sets[key] = set
}

func newReleaseSet() *releaseSet {
	return &releaseSet{index: map[string]int{}, revision: releaseSetRevisions.Add(1)}
}

// addStored appends one stored row, in the stored order, up to the bound.
func (set *releaseSet) addStored(member string, batch int, data string) {
	if len(set.members) >= maxReleaseSetMembers {
		return
	}
	var rel core.Release
	if json.Unmarshal([]byte(data), &rel) != nil || rel.ID == "" {
		return
	}
	if _, dup := set.index[member]; dup {
		return
	}
	set.index[member] = len(set.members)
	set.members = append(set.members, releaseSetMember{key: member, batch: batch, rel: rel})
	set.batches = max(set.batches, batch)
}

// loadReleaseSet reads a title's stored set. nil means the read failed.
func (s *Service) loadReleaseSet(ctx context.Context, key core.RatingKey) *releaseSet {
	set := newReleaseSet()
	if s.db == nil {
		return set
	}
	rows, err := s.db.QueryContext(ctx, `SELECT member,batch,release_json FROM resolver_release_set
		WHERE rating_key=? ORDER BY batch,seq,member LIMIT `+strconv.Itoa(maxReleaseSetMembers), int64(key))
	if err != nil {
		return nil
	}
	defer rows.Close()
	for rows.Next() {
		var member, data string
		var batch int
		if rows.Scan(&member, &batch, &data) != nil {
			return nil
		}
		set.addStored(member, batch, data)
	}
	if rows.Err() != nil {
		return nil
	}
	set.persisted = len(set.members)
	return set
}

// releaseSetFillBatch bounds the titles one background set read covers.
const releaseSetFillBatch = 100

// ReleaseSetPublished reports whether this process holds the title's
// release set (known, or known to be empty), without any I/O. A list card
// lists versions only from a held set. A set not held is read behind the
// caller, with the other titles waiting for theirs, so a later list has it.
func (s *Service) ReleaseSetPublished(t *core.Title) bool {
	if s == nil || t == nil || t.Key == 0 {
		return true
	}
	if kind := t.Key.Kind(); kind != core.KindMovie && kind != core.KindEpisode {
		// The resolver lists no indexer versions for other kinds.
		return true
	}
	if s.db == nil {
		return true
	}
	s.relSets.mu.Lock()
	if s.relSets.sets[t.Key] != nil {
		s.relSets.mu.Unlock()
		return true
	}
	if s.relSets.loading == nil {
		s.relSets.loading = make(map[core.RatingKey]bool)
	}
	if len(s.relSets.loading) < maxReleaseSetTitles {
		s.relSets.loading[t.Key] = true
	}
	start := !s.relSets.filling
	if start {
		s.relSets.filling = true
		s.relSets.reads.Add()
	}
	s.relSets.mu.Unlock()
	if start {
		s.bgMu.Lock()
		closed := s.bgClosed || s.bgCtx == nil
		if !closed {
			s.bgWG.Add(1)
		}
		s.bgMu.Unlock()
		if closed {
			s.relSets.mu.Lock()
			s.relSets.loading, s.relSets.filling = nil, false
			s.relSets.mu.Unlock()
			s.relSets.reads.Done()
		} else {
			go s.fillReleaseSets()
		}
	}
	return false
}

// ReleaseSetReadsIdle signals when the outstanding list-card reads finish.
// A caller rendering a list never waits for these reads.
func (s *Service) ReleaseSetReadsIdle() <-chan struct{} {
	return s.relSets.reads.Idle()
}

// fillReleaseSets reads the sets ReleaseSetPublished found missing, a
// batch of titles per statement, until none is waiting.
func (s *Service) fillReleaseSets() {
	defer s.bgWG.Done()
	defer s.relSets.reads.Done()
	for {
		s.relSets.mu.Lock()
		keys := make([]core.RatingKey, 0, min(len(s.relSets.loading), releaseSetFillBatch))
		for key := range s.relSets.loading {
			if len(keys) == releaseSetFillBatch {
				break
			}
			keys = append(keys, key)
		}
		if len(keys) == 0 || s.bgCtx.Err() != nil {
			s.relSets.loading = nil
			s.relSets.filling = false
			s.relSets.mu.Unlock()
			return
		}
		s.relSets.mu.Unlock()
		sets := s.loadReleaseSets(s.bgCtx, keys)
		s.relSets.mu.Lock()
		for _, key := range keys {
			delete(s.relSets.loading, key)
			// A search completed while the rows were read keeps its set.
			if set := sets[key]; set != nil && s.relSets.sets[key] == nil {
				s.keepReleaseSetLocked(key, set)
			}
		}
		s.relSets.mu.Unlock()
		if sets == nil {
			// The read failed: later lists ask again.
			s.relSets.mu.Lock()
			s.relSets.loading = nil
			s.relSets.filling = false
			s.relSets.mu.Unlock()
			return
		}
	}
}

// loadReleaseSets reads several titles' stored sets in one statement. Every
// key gets a set (empty when nothing is stored). nil means the read failed.
func (s *Service) loadReleaseSets(ctx context.Context, keys []core.RatingKey) map[core.RatingKey]*releaseSet {
	out := make(map[core.RatingKey]*releaseSet, len(keys))
	args := make([]any, len(keys))
	for i, key := range keys {
		out[key] = newReleaseSet()
		args[i] = int64(key)
	}
	rows, err := s.db.QueryContext(ctx, `SELECT rating_key,member,batch,release_json FROM resolver_release_set
		WHERE rating_key IN (`+store.Placeholders(len(keys))+`) ORDER BY rating_key,batch,seq,member`, args...)
	if err != nil {
		return nil
	}
	defer rows.Close()
	for rows.Next() {
		var key int64
		var member, data string
		var batch int
		if rows.Scan(&key, &member, &batch, &data) != nil {
			return nil
		}
		if set := out[core.RatingKey(key)]; set != nil {
			set.addStored(member, batch, data)
		}
	}
	if rows.Err() != nil {
		return nil
	}
	for _, set := range out {
		set.persisted = len(set.members)
	}
	return out
}

// unionReleaseSet adds a completed search's releases to the title's set.
// The set in memory changes at once; the rows are written in the
// background (the bookkeeping queue), never on the caller's statement path.
func (s *Service) unionReleaseSet(key core.RatingKey, results []core.Release) {
	s.queueReleaseSetWrite(s.addToReleaseSet(key, results, s.preloadReleaseSet(key, results)))
}

// preloadReleaseSet reads the title's stored set when this process does
// not hold it, so addToReleaseSet adds to what earlier searches stored
// without a database read. nil: nothing to load, or the read failed.
func (s *Service) preloadReleaseSet(key core.RatingKey, results []core.Release) *releaseSet {
	if s == nil || key == 0 || len(results) == 0 {
		return nil
	}
	s.relSets.mu.Lock()
	held := s.relSets.sets[key] != nil
	s.relSets.mu.Unlock()
	if held {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return s.loadReleaseSet(ctx, key)
}

// addToReleaseSet adds results to the title's set in memory, without any
// I/O (the caller may hold the search cache's lock, so the set changes
// before the completed search is visible). loaded is the stored set
// preloadReleaseSet read, used when this process does not hold it. The
// returned key, when non-zero, has members to write: queueReleaseSetWrite.
func (s *Service) addToReleaseSet(key core.RatingKey, results []core.Release, loaded *releaseSet) core.RatingKey {
	if s == nil || key == 0 || len(results) == 0 {
		return 0
	}
	s.relSets.mu.Lock()
	defer s.relSets.mu.Unlock()
	set := s.relSets.sets[key]
	if set == nil {
		if loaded == nil {
			// The stored rows could not be read: adding to an empty set
			// here would put these releases ahead of the stored ones.
			return 0
		}
		set = loaded
		s.keepReleaseSetLocked(key, set)
	}
	batch := set.batches + 1
	added := false
	for _, r := range results {
		if len(set.members) >= maxReleaseSetMembers {
			break
		}
		if r.ID == "" || isNativeLocalFile(r) {
			continue
		}
		member := releaseSetMemberKey(r)
		if _, ok := set.index[member]; ok {
			continue
		}
		stored, _, ok := storedReleaseSetDescriptor(r)
		if !ok {
			continue
		}
		full := r
		set.index[member] = len(set.members)
		set.members = append(set.members, releaseSetMember{key: member, batch: batch, rel: stored, full: &full})
		added = true
	}
	if !added {
		if set.persisted < len(set.members) && !set.queued {
			// An earlier write did not finish: retry it.
			return key
		}
		return 0
	}
	set.batches = batch
	set.revision = releaseSetRevisions.Add(1)
	return key
}

// queueReleaseSetWrite queues one write of every member of the title's set
// the database does not hold yet. At most one write per title is queued; it
// reads the members when it runs, so it also writes members added after it
// was queued. The job is never displaced from the queue.
func (s *Service) queueReleaseSetWrite(key core.RatingKey) {
	if key == 0 {
		return
	}
	s.relSets.mu.Lock()
	set := s.relSets.sets[key]
	if set == nil || set.queued || set.persisted >= len(set.members) {
		s.relSets.mu.Unlock()
		return
	}
	if s.db == nil {
		set.persisted = len(set.members)
		s.relSets.mu.Unlock()
		return
	}
	set.queued = true
	s.relSets.mu.Unlock()
	s.queueBookkeeping(bookkeepingJob{choice: true, keep: true, write: func(ctx context.Context) error {
		type row struct {
			member     string
			batch, seq int
			data       []byte
		}
		s.relSets.mu.Lock()
		if s.relSets.sets[key] != set {
			// The owner's Forget cleared the set while this was queued.
			s.relSets.mu.Unlock()
			return nil
		}
		set.queued = false
		from, to := set.persisted, len(set.members)
		rows := make([]row, 0, to-from)
		for i := from; i < to; i++ {
			m := set.members[i]
			_, data, ok := storedReleaseSetDescriptor(m.rel)
			if !ok {
				continue
			}
			rows = append(rows, row{member: m.key, batch: m.batch, seq: i, data: data})
		}
		s.relSets.mu.Unlock()
		err := s.writeReleaseSetRows(ctx, key, func(exec func(member string, batch, seq int, data []byte) error) error {
			for _, r := range rows {
				if err := exec(r.member, r.batch, r.seq, r.data); err != nil {
					return err
				}
			}
			return nil
		})
		s.relSets.mu.Lock()
		if err == nil && s.relSets.sets[key] == set && set.persisted >= from {
			set.persisted = max(set.persisted, to)
		}
		s.relSets.mu.Unlock()
		if err == nil {
			s.notify("relset:" + strconv.FormatInt(int64(key), 10))
		}
		return err
	}})
}

func (s *Service) writeReleaseSetRows(ctx context.Context, key core.RatingKey, each func(exec func(member string, batch, seq int, data []byte) error) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	err = each(func(member string, batch, seq int, data []byte) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO resolver_release_set(rating_key,member,batch,seq,release_json)
			VALUES (?,?,?,?,?) ON CONFLICT(rating_key,member) DO NOTHING`,
			int64(key), member, batch, seq, string(data))
		return err
	})
	if err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

// forgetReleaseSet clears a title's set (the owner's Forget).
func (s *Service) forgetReleaseSet(ctx context.Context, key core.RatingKey) error {
	s.relSets.mu.Lock()
	delete(s.relSets.sets, key)
	s.relSets.mu.Unlock()
	if s.db == nil {
		return nil
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM resolver_release_set WHERE rating_key=?`, int64(key)); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	s.notify("relset:" + strconv.FormatInt(int64(key), 10))
	return nil
}

// dropReleaseSet forgets the in-memory copy of a set another node changed;
// the next read loads it again.
func (s *Service) dropReleaseSet(key core.RatingKey) {
	s.relSets.mu.Lock()
	defer s.relSets.mu.Unlock()
	if set := s.relSets.sets[key]; set != nil && !set.unwritten() {
		delete(s.relSets.sets, key)
	}
}
