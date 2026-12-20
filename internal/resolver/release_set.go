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
	pending  int
}

type releaseSetState struct {
	mu   sync.Mutex
	sets map[core.RatingKey]*releaseSet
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
			if v.pending == 0 {
				delete(s.relSets.sets, k)
				if len(s.relSets.sets) < maxReleaseSetTitles/2 {
					break
				}
			}
		}
	}
	s.relSets.sets[key] = set
}

// loadReleaseSet reads a title's stored set. nil means the read failed.
func (s *Service) loadReleaseSet(ctx context.Context, key core.RatingKey) *releaseSet {
	set := &releaseSet{index: map[string]int{}, revision: releaseSetRevisions.Add(1)}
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
		var rel core.Release
		if json.Unmarshal([]byte(data), &rel) != nil || rel.ID == "" {
			continue
		}
		if _, dup := set.index[member]; dup {
			continue
		}
		set.index[member] = len(set.members)
		set.members = append(set.members, releaseSetMember{key: member, batch: batch, rel: rel})
		set.batches = max(set.batches, batch)
	}
	if rows.Err() != nil {
		return nil
	}
	return set
}

// unionReleaseSet adds a completed search's releases to the title's set.
// The set in memory changes at once; the rows are written in the
// background (the bookkeeping queue), never on the caller's statement path.
func (s *Service) unionReleaseSet(key core.RatingKey, results []core.Release) {
	if s == nil || key == 0 || len(results) == 0 {
		return
	}
	s.relSets.mu.Lock()
	set := s.relSets.sets[key]
	s.relSets.mu.Unlock()
	if set == nil {
		// Read what earlier searches stored before adding to it. This is a
		// read; the write below is queued.
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		loaded := s.loadReleaseSet(ctx, key)
		cancel()
		if loaded == nil {
			// The stored rows could not be read: adding to an empty set
			// here would put these releases ahead of the stored ones.
			return
		}
		s.relSets.mu.Lock()
		if set = s.relSets.sets[key]; set == nil {
			set = loaded
			s.keepReleaseSetLocked(key, set)
		}
		s.relSets.mu.Unlock()
	}
	type row struct {
		member string
		batch  int
		seq    int
		data   []byte
	}
	var write []row
	s.relSets.mu.Lock()
	batch := set.batches + 1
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
		stored, data, ok := storedReleaseSetDescriptor(r)
		if !ok {
			continue
		}
		full := r
		set.index[member] = len(set.members)
		write = append(write, row{member: member, batch: batch, seq: len(set.members), data: data})
		set.members = append(set.members, releaseSetMember{key: member, batch: batch, rel: stored, full: &full})
	}
	if len(write) == 0 {
		s.relSets.mu.Unlock()
		return
	}
	set.batches = batch
	set.revision = releaseSetRevisions.Add(1)
	set.pending++
	s.relSets.mu.Unlock()
	done := func() {
		s.relSets.mu.Lock()
		set.pending--
		s.relSets.mu.Unlock()
	}
	if s.db == nil {
		done()
		return
	}
	s.queueBookkeeping(bookkeepingJob{choice: true, write: func(ctx context.Context) error {
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		for _, r := range write {
			if _, err := tx.ExecContext(ctx, `INSERT INTO resolver_release_set(rating_key,member,batch,seq,release_json)
				VALUES (?,?,?,?,?) ON CONFLICT(rating_key,member) DO NOTHING`,
				int64(key), r.member, r.batch, r.seq, string(r.data)); err != nil {
				_ = tx.Rollback()
				return err
			}
		}
		if err = tx.Commit(); err == nil {
			done()
			s.notify("relset:" + strconv.FormatInt(int64(key), 10))
		}
		return err
	}})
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
	if set := s.relSets.sets[key]; set != nil && set.pending == 0 {
		delete(s.relSets.sets, key)
	}
}

// releaseSetReleases returns the set's members as a list ranks them, and
// the releases this process found for them (for the rows it offers).
func releaseSetReleases(members []releaseSetMember) []core.Release {
	out := make([]core.Release, 0, len(members))
	for _, m := range members {
		out = append(out, m.rel)
	}
	return out
}
