package core

import "cmp"

// ReleaseOrderSQL uses the indexed Unix-second release value, then the store's
// stable item identifier ascending. Zero is the stored value for an unknown
// date. Owner-created catalogue items can carry the older year-one sentinel.
// Both values sort numerically, so dates before 1970 can precede undated items
// in ascending lists (and follow them in descending lists).
func ReleaseOrderSQL(dateColumn, keyColumn string, desc bool) string {
	direction := " ASC"
	if desc {
		direction = " DESC"
	}
	return dateColumn + direction + ", " + keyColumn + " ASC"
}

// CompareTitleRelease matches the indexed catalogue and plugin release orders.
// Catalogue items use numeric keys. Plugin items use their stored item refs.
func CompareTitleRelease(a, b Title, desc bool) int {
	stamp := func(t Title) int64 {
		if !t.Released.IsZero() {
			return t.Released.Unix()
		}
		return t.StoredReleaseTimestamp
	}
	if order := cmp.Compare(stamp(a), stamp(b)); order != 0 {
		if desc {
			return -order
		}
		return order
	}
	if order := cmp.Compare(a.ItemRef, b.ItemRef); order != 0 {
		return order
	}
	return cmp.Compare(a.Key, b.Key)
}
