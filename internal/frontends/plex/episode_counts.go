package plex

import "github.com/braedonsaunders/ether/internal/frontends/plex/model"

// withoutEpisodeCounts returns mc with leafCount and viewedLeafCount left
// off every show and season, at the top level and inside hubs. Plex apps
// draw a poster's episode count badge from those two attributes.
//
// Containers can be shared with the Home cache, so changed slices are
// copied and mc itself is never modified.
func withoutEpisodeCounts(mc *model.MediaContainer) *model.MediaContainer {
	if mc == nil {
		return mc
	}
	out := *mc
	changed, hubsCopied := false, false
	if items, ok := metadataWithoutCounts(mc.Metadata); ok {
		out.Metadata, changed = items, true
	}
	if dirs, ok := directoriesWithoutCounts(mc.Directory); ok {
		out.Directory, changed = dirs, true
	}
	for i := range mc.Hub {
		items, metaChanged := metadataWithoutCounts(mc.Hub[i].Metadata)
		dirs, dirChanged := directoriesWithoutCounts(mc.Hub[i].Directory)
		if !metaChanged && !dirChanged {
			continue
		}
		if !hubsCopied {
			out.Hub, hubsCopied = append([]model.Hub(nil), mc.Hub...), true
		}
		changed = true
		if metaChanged {
			out.Hub[i].Metadata = items
		}
		if dirChanged {
			out.Hub[i].Directory = dirs
		}
	}
	if !changed {
		return mc
	}
	return &out
}

func countedType(kind string) bool { return kind == "show" || kind == "season" }

func metadataWithoutCounts(items []model.Metadata) ([]model.Metadata, bool) {
	var out []model.Metadata
	for i := range items {
		if !countedType(items[i].Type) || items[i].LeafCount == nil && items[i].ViewedLeafCount == nil {
			continue
		}
		if out == nil {
			out = append([]model.Metadata(nil), items...)
		}
		out[i].LeafCount, out[i].ViewedLeafCount = nil, nil
	}
	return out, out != nil
}

func directoriesWithoutCounts(dirs []model.Directory) ([]model.Directory, bool) {
	var out []model.Directory
	for i := range dirs {
		if !countedType(dirs[i].Type) || dirs[i].LeafCount == nil && dirs[i].ViewedLeafCount == nil {
			continue
		}
		if out == nil {
			out = append([]model.Directory(nil), dirs...)
		}
		out[i].LeafCount, out[i].ViewedLeafCount = nil, nil
	}
	return out, out != nil
}
