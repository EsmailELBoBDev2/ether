package livetv

import (
	"cmp"
	"encoding/binary"
	"hash/fnv"
	"math"
	"slices"
	"strconv"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

// A channel's plan is worked out from the lengths of its titles, so a new length
// would move everything that ever aired. Each length therefore counts from a
// moment on: a title takes the one that counts at its own start. What began
// before that moment stays where it was, and the plan goes on behind it.
type titleLengths struct {
	of map[core.RatingKey][]titleLength // by from
	// changes are the moments from which any length counts, in order.
	changes []int64
	// loops are places of a list that plays in an endless loop, in order. A plan
	// begins at the last one before it instead of counting from the channel's epoch.
	loops []loopPlace
	// digest changes with the lengths. It is part of a compiled guide's recipe.
	digest string
}

// loopPlace is that the title at index of a channel's list starts at that moment.
type loopPlace struct {
	at    int64 // Unix milliseconds
	index int
	order string // loopOrder of that list
}

type titleLength struct {
	from   int64 // Unix milliseconds
	length int64 // milliseconds
}

func newTitleLengths(rows map[core.RatingKey][]titleLength, loops []loopPlace, digest string) *titleLengths {
	if len(rows) == 0 {
		return nil
	}
	l := &titleLengths{of: rows, loops: loops, digest: digest}
	slices.SortFunc(l.loops, func(a, b loopPlace) int { return cmp.Compare(a.at, b.at) })
	for _, lengths := range rows {
		slices.SortFunc(lengths, func(a, b titleLength) int { return cmp.Compare(a.from, b.from) })
		for _, length := range lengths {
			l.changes = append(l.changes, length.from)
		}
	}
	slices.Sort(l.changes)
	l.changes = slices.Compact(l.changes)
	return l
}

// at returns a title as long as it is when it starts at that moment.
func (l *titleLengths) at(item Item, start time.Time) Item {
	if l == nil || item.Key == 0 {
		return item
	}
	at := start.UnixMilli()
	for _, length := range l.of[item.Key] {
		if length.from > at {
			break
		}
		item.DurationMS = length.length
	}
	return item
}

// nextChange is the first moment after at from which another length counts.
func (l *titleLengths) nextChange(at time.Time) time.Time {
	if l != nil {
		if i, _ := slices.BinarySearch(l.changes, at.UnixMilli()+1); i < len(l.changes) {
			return time.UnixMilli(l.changes[i])
		}
	}
	return time.UnixMilli(math.MaxInt64 / int64(time.Millisecond))
}

// loopOrder identifies the order of a list. A place in another one means nothing.
func loopOrder(ordered []Item) string {
	h := fnv.New64a()
	var b [8]byte
	for _, item := range ordered {
		binary.LittleEndian.PutUint64(b[:], uint64(item.Key))
		h.Write(b[:])
		h.Write([]byte(item.Slate))
	}
	return strconv.FormatUint(h.Sum64(), 36)
}

// loopStart is where a plan of the list from a moment on begins to count.
func (l *titleLengths) loopStart(ordered []Item, epoch, from time.Time) (at time.Time, index int) {
	if l == nil || len(l.loops) == 0 {
		return epoch, 0
	}
	order := loopOrder(ordered)
	for _, place := range slices.Backward(l.loops) {
		if place.at <= from.UnixMilli() && place.order == order && place.index < len(ordered) {
			return time.UnixMilli(place.at).UTC(), place.index
		}
	}
	return epoch, 0
}
