package silo

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/braedonsaunders/ether/internal/frontend"
)

type skipSettings struct {
	introMode              string
	autoIntro, autoCredits bool
	autoRecap              bool
}

func (s skipSettings) hideIntro() bool { return s.introMode == "never" }

func (s skipSettings) seekIntro() bool {
	return s.introMode == "always" || (s.autoIntro && s.introMode != "never")
}

func (i *instance) skipSettings(r *http.Request, viewer *frontend.Viewer) skipSettings {
	settings := skipSettings{introMode: "ask"}
	var mode string
	if json.Unmarshal(i.effectiveSetting(r, viewer, "playback.intro_skip_mode"), &mode) == nil {
		switch mode {
		case "never", "ask", "always":
			settings.introMode = mode
		}
	}
	settings.autoIntro = settingBool(i.effectiveSetting(r, viewer, "playback.auto_skip_intro"))
	settings.autoCredits = settingBool(i.effectiveSetting(r, viewer, "playback.auto_skip_credits"))
	settings.autoRecap = settingBool(i.effectiveSetting(r, viewer, "playback.auto_skip_recap"))
	return settings
}

func settingBool(raw json.RawMessage) bool {
	var value bool
	if json.Unmarshal(raw, &value) != nil {
		return false
	}
	return value
}

func (i *instance) subtitleSyncMS(r *http.Request, viewer *frontend.Viewer) int {
	var value int
	if json.Unmarshal(i.effectiveSetting(r, viewer, "player.subtitle_sync_ms"), &value) != nil || value < -10000 || value > 10000 {
		return 0
	}
	return value
}

func (i *instance) effectiveSetting(r *http.Request, viewer *frontend.Viewer, key string) json.RawMessage {
	definition, ok := settingDefinitions[key]
	if !ok {
		return nil
	}
	fallback := json.RawMessage(definition.defaultJSON)
	if viewer == nil || i.host.Preferences == nil {
		return fallback
	}
	for _, scope := range []string{"profile_device", "profile_series", "profile_library", "profile_client", "profile", "account"} {
		if !definition.acceptsScope(scope) {
			continue
		}
		id, ok := i.settingScope(r, viewer, scope)
		if !ok {
			continue
		}
		stored, found, err := i.getSetting(r, viewer, key, scope, id)
		if err != nil || !found {
			continue
		}
		return stored.Value
	}
	if definition.acceptsScope("profile") {
		for field, settingKey := range profileSettings {
			if settingKey != key {
				continue
			}
			raw, err := i.host.Preferences.Get(r.Context(), viewer, "profile", profileKey)
			if err != nil {
				break
			}
			var saved map[string]any
			if json.Unmarshal(raw, &saved) != nil {
				break
			}
			if value, ok := saved[field]; !ok {
				break
			} else if encoded, err := json.Marshal(value); err == nil {
				return encoded
			}
		}
	}
	return fallback
}

type fileTimeline struct {
	duration     time.Duration
	fileMarkers  []frontend.Marker
	titleMarkers []frontend.Marker
}

func countProbedFiles(versions []frontend.Version) int {
	count := 0
	for _, version := range versions {
		if !version.Media.Estimated && version.Media.Duration > 0 {
			count++
		}
	}
	return count
}

func newFileTimeline(version frontend.Version, titleMarkers []frontend.Marker, singleFile bool) fileTimeline {
	if version.Media.Estimated || version.Media.Duration <= 0 {
		return fileTimeline{}
	}
	timeline := fileTimeline{duration: version.Media.Duration}
	if len(version.Markers) > 0 {
		timeline.fileMarkers = timeline.validMarkers(version.Markers)
	} else if singleFile {
		timeline.titleMarkers = timeline.validMarkers(titleMarkers)
	}
	return timeline
}

func (f fileTimeline) validMarkers(markers []frontend.Marker) []frontend.Marker {
	var valid []frontend.Marker
	for _, marker := range markers {
		switch marker.Type {
		case "intro", "credits", "recap", "preview":
		default:
			continue
		}
		if marker.Start >= 0 && marker.End > marker.Start && marker.End <= f.duration {
			valid = append(valid, marker)
		}
	}
	return valid
}

func (f fileTimeline) markers() []frontend.Marker {
	if f.fileMarkers != nil {
		return f.fileMarkers
	}
	return f.titleMarkers
}

func (f fileTimeline) segments(hideIntro bool) []any {
	markers := f.markers()
	out := make([]any, 0, len(markers))
	for _, marker := range markers {
		if hideIntro && marker.Type == "intro" {
			continue
		}
		out = append(out, map[string]any{"kind": marker.Type, "start_seconds": marker.Start.Seconds(), "end_seconds": marker.End.Seconds()})
	}
	return out
}

func (i *instance) hideIntroMarker(r *http.Request, viewer *frontend.Viewer) bool {
	return i.skipSettings(r, viewer).hideIntro()
}

func attachWatchMarkers(item map[string]any, segments []any) {
	for _, raw := range segments {
		segment, _ := raw.(map[string]any)
		kind, _ := segment["kind"].(string)
		switch kind {
		case "intro", "credits", "recap", "preview":
		default:
			continue
		}
		if _, exists := item[kind]; exists {
			continue
		}
		item[kind] = map[string]any{"start_seconds": segment["start_seconds"], "end_seconds": segment["end_seconds"]}
	}
}

func (i *instance) skipIntroAtStart(r *http.Request, viewer *frontend.Viewer, scope frontend.VersionScope, key frontend.RatingKey, versionHandle string, position time.Duration) time.Duration {
	settings := i.skipSettings(r, viewer)
	if (!settings.seekIntro() && !settings.autoCredits && !settings.autoRecap) || i.host.Experience == nil {
		return position
	}
	detail, err := i.host.Experience.Item(r.Context(), frontend.ItemRequest{Viewer: viewer, Device: device(r), Key: key})
	if err != nil {
		return position
	}
	scope.Viewer, scope.Device = viewer, device(r)
	versions, err := i.listedSourceVersions(r, scope, detail)
	if err != nil {
		return position
	}
	if versionHandle == "" {
		if len(versions) == 1 {
			return settings.seekPastMarkers(position, newFileTimeline(versions[0], detail.Markers, true).markers())
		}
		return position
	}
	if i.host.VersionHandles == nil {
		return position
	}
	target, err := i.host.VersionHandles.Resolve(r.Context(), scope, versionHandle)
	if err != nil || target.Item != key || target.Release == "" {
		return position
	}
	for _, version := range versions {
		if version.ID == target.Release {
			timeline := newFileTimeline(version, detail.Markers, countProbedFiles(versions) == 1)
			return settings.seekPastMarkers(position, timeline.markers())
		}
	}
	return position
}

// A detail-source offer has no version handle. Its measured duration is
// available on the admitted plan, after the source has been matched.
func (i *instance) skipDetailSourceAtStart(r *http.Request, scope frontend.VersionScope, key frontend.RatingKey, media frontend.MediaInfo, position time.Duration) time.Duration {
	settings := i.skipSettings(r, scope.Viewer)
	if (!settings.seekIntro() && !settings.autoCredits && !settings.autoRecap) || i.host.Experience == nil {
		return position
	}
	detail, err := i.host.Experience.Item(r.Context(), frontend.ItemRequest{Viewer: scope.Viewer, Device: scope.Device, Key: key})
	if err != nil {
		return position
	}
	listed, err := i.listedSourceVersions(r, scope, detail)
	if err != nil {
		return position
	}
	timeline := newFileTimeline(frontend.Version{Media: media}, detail.Markers, countProbedFiles(listed) == 0)
	return settings.seekPastMarkers(position, timeline.markers())
}

func (s skipSettings) seekPastMarkers(position time.Duration, markers []frontend.Marker) time.Duration {
	for range len(markers) {
		previous := position
		for _, marker := range markers {
			enabled := marker.Type == "intro" && s.seekIntro() || marker.Type == "credits" && s.autoCredits || marker.Type == "recap" && s.autoRecap
			if enabled && position >= marker.Start && position < marker.End {
				position = marker.End
			}
		}
		if position == previous {
			break
		}
	}
	return position
}
