package adapters

import (
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

// chapterTracks only splits a single file when the declared chapter intervals
// are usable. Otherwise its normal whole-file child retains the markers.
func chapterTracks(parent core.Title) []core.Title {
	if len(parent.AudioChapters) == 0 || parent.ChildCount > 1 {
		return nil
	}
	if len(parent.AudioChapters) == 1 && parent.AudioChapters[0].End <= parent.AudioChapters[0].Start && parent.AudioChapters[0].Start == 0 {
		return nil
	}
	var previous time.Duration
	tracks := make([]core.Title, 0, len(parent.AudioChapters))
	for i, marker := range parent.AudioChapters {
		if marker.End <= marker.Start {
			if i+1 < len(parent.AudioChapters) {
				marker.End = parent.AudioChapters[i+1].Start
			} else {
				marker.End = parent.Runtime
			}
		}
		if marker.Start < previous || marker.End <= marker.Start ||
			parent.Runtime > 0 && marker.End > parent.Runtime+2*time.Second {
			return nil
		}
		if parent.Runtime > 0 {
			marker.End = min(marker.End, parent.Runtime)
			if marker.End <= marker.Start {
				return nil
			}
		}
		key, ok := core.PluginChapterKey(parent.Key, i)
		if !ok {
			return nil
		}
		t := parent
		t.Key, t.Type, t.MediaRole = key, core.TypeEpisode, core.MediaRolePart
		t.Title, t.SortTitle, t.Runtime = marker.Title, marker.Title, marker.End-marker.Start
		t.ParentKey, t.ParentTitle = parent.Key, parent.Title
		t.ShowKey, t.ShowTitle = 0, ""
		t.ItemIndex, t.Episode, t.Disc, t.Season = i+1, i+1, 1, 1
		t.ChildCount, t.LeafCount = 0, 0
		t.AudioChapter, t.AudioChapters = &marker, nil
		tracks = append(tracks, t)
		previous = marker.End
	}
	return tracks
}
