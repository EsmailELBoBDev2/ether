package quality

import (
	"cmp"
	"slices"

	"github.com/braedonsaunders/ether/internal/core"
)

// OrderedVersionMenu returns the display order without changing the resolver's
// candidate priority. Callers with positional playback must issue this order.
func OrderedVersionMenu(versions []core.ReleaseVariant) []core.ReleaseVariant {
	if len(versions) < 2 {
		return versions
	}
	order := VersionMenuOrder(versions)
	out := make([]core.ReleaseVariant, len(versions))
	for n, at := range order {
		out[n] = versions[at]
	}
	return out
}

// VersionMenuOrder keeps the original indices available for prefetched facts.
func VersionMenuOrder(versions []core.ReleaseVariant) []int {
	type entry struct {
		index, height, priority int
	}
	entries := make([]entry, len(versions))
	for n, v := range versions {
		priority := 2
		if VersionReady(v) {
			priority = 1
		} else if core.IsAlternativeVersionSlot(v.ID) {
			priority = 3
		}
		height := versionMenuHeight(v)
		switch {
		case v.Auto:
			height, priority = 0, 0
		case v.ID == core.MoreVersionsSelector:
			height = -1
		}
		entries[n] = entry{n, height, priority}
	}
	slices.SortStableFunc(entries, func(a, b entry) int {
		if a.priority == 0 || b.priority == 0 {
			return cmp.Compare(a.priority, b.priority)
		}
		if a.height != b.height {
			return cmp.Compare(b.height, a.height)
		}
		return cmp.Compare(a.priority, b.priority)
	})
	order := make([]int, len(entries))
	for n, entry := range entries {
		order[n] = entry.index
	}
	return order
}

func VersionReady(v core.ReleaseVariant) bool {
	return v.Availability == core.VersionInstant || v.Availability == core.VersionCached
}

func versionMenuHeight(v core.ReleaseVariant) int {
	if video := v.Info.Video(); video != nil && (video.Width > 0 || video.Height > 0) {
		return core.ResolutionTier(video.Width, video.Height)
	}
	return v.Release.Info.ResolutionTier()
}
