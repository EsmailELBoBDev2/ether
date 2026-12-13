package frontend

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

var ErrPreferencesLimit = errors.New("frontend preferences limit exceeded")
var ErrInvalidPreferences = errors.New("invalid frontend preferences")

// ErrPreferencesNotFound identifies a missing record without exposing storage.
var ErrPreferencesNotFound = core.ErrNotFound

// Preferences stores presentation state for the bound surface. Viewer must be
// obtained from the current authenticated session. These values are not policy.
type Preferences interface {
	Get(context.Context, *core.Viewer, string, string) (json.RawMessage, error)
	Put(context.Context, *core.Viewer, string, string, json.RawMessage) error
	Delete(context.Context, *core.Viewer, string, string) error
}

// VersionedPreferences provides cluster-safe per-record revisions for wire
// contracts that require a revision to advance on every write.
type VersionedPreferences interface {
	GetVersioned(context.Context, *core.Viewer, string, string) (json.RawMessage, int64, time.Time, error)
	PutVersioned(context.Context, *core.Viewer, string, string, json.RawMessage) (int64, time.Time, error)
}

// PreferenceUpdate receives nil only when the preference does not exist.
// Returning an error leaves the saved document untouched.
type PreferenceUpdate func(current json.RawMessage) (json.RawMessage, error)

type UpdatingPreferences interface {
	Update(context.Context, *core.Viewer, string, string, PreferenceUpdate) error
}

// SubtitlePreferenceUpdate applies the supplied fields to current subtitle settings.
type SubtitlePreferenceUpdate func(*TrackPreferences)

// PreferencesWithSubtitles commits a presentation change together with a
// change to the viewer's shared subtitle rules.
type PreferencesWithSubtitles interface {
	UpdateWithSubtitles(context.Context, *core.Viewer, string, string, PreferenceUpdate, SubtitlePreferenceUpdate) error
}
