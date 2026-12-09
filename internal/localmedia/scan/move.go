package scan

import (
	"path"
	"time"
)

// moveBuffer pairs Added with Missing entries across directories. It is a
// bounded window: when full, the oldest unpaired entries are flushed as
// plain Added/Missing, so memory stays flat on huge reshuffles.
type moveBuffer struct {
	capacity int
	added    []Entry
	missing  []Entry
}

func newMoveBuffer(capacity int) *moveBuffer { return &moveBuffer{capacity: capacity} }

type fallbackKey struct {
	size int64
	mod  time.Time
	base string
}

func fallKey(e Entry) fallbackKey {
	return fallbackKey{size: e.Size, mod: e.ModTime, base: fold(path.Base(e.RelPath))}
}

func sameIdentity(a, b Entry) bool {
	if !a.Key.IsZero() && a.Key == b.Key {
		return true
	}
	if a.Key.IsZero() && b.Key.IsZero() {
		return fallKey(a) == fallKey(b)
	}
	return false
}

// pairMoves pairs entries from one directory, emitting Moved changes via
// emit, and returns the unpaired remainders.
func pairMoves(added, missing []Entry, emit func(Change)) ([]Entry, []Entry) {
	var restAdded []Entry
	used := make([]bool, len(missing))
	for _, a := range added {
		matched := -1
		for i, m := range missing {
			if !used[i] && sameIdentity(a, m) {
				matched = i
				break
			}
		}
		if matched >= 0 {
			used[matched] = true
			emit(Change{Op: Moved, Entry: a, FromRelPath: missing[matched].RelPath})
		} else {
			restAdded = append(restAdded, a)
		}
	}
	var restMissing []Entry
	for i, m := range missing {
		if !used[i] {
			restMissing = append(restMissing, m)
		}
	}
	return restAdded, restMissing
}

func (b *moveBuffer) addAdded(e Entry) []Change {
	for i, m := range b.missing {
		if sameIdentity(e, m) {
			b.missing = append(b.missing[:i], b.missing[i+1:]...)
			return []Change{{Op: Moved, Entry: e, FromRelPath: m.RelPath}}
		}
	}
	b.added = append(b.added, e)
	return b.spill()
}

func (b *moveBuffer) addMissing(e Entry) []Change {
	for i, a := range b.added {
		if sameIdentity(a, e) {
			b.added = append(b.added[:i], b.added[i+1:]...)
			return []Change{{Op: Moved, Entry: a, FromRelPath: e.RelPath}}
		}
	}
	b.missing = append(b.missing, e)
	return b.spill()
}

func (b *moveBuffer) spill() []Change {
	var out []Change
	for len(b.added)+len(b.missing) > b.capacity {
		if len(b.added) > 0 {
			out = append(out, Change{Op: Added, Entry: b.added[0]})
			b.added = b.added[1:]
		} else {
			out = append(out, Change{Op: Missing, Entry: b.missing[0]})
			b.missing = b.missing[1:]
		}
	}
	return out
}

func (b *moveBuffer) drain() []Change {
	var out []Change
	// Final pairing attempt across whatever remains.
	added, missing := pairMoves(b.added, b.missing, func(c Change) { out = append(out, c) })
	for _, e := range added {
		out = append(out, Change{Op: Added, Entry: e})
	}
	for _, e := range missing {
		out = append(out, Change{Op: Missing, Entry: e})
	}
	b.added, b.missing = nil, nil
	return out
}
