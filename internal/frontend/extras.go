package frontend

import (
	"strings"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

// MaxExtras caps how many extras one title advertises.
const MaxExtras = 10

// ExtraSourceCommand marks an ExtraClip whose video is resolved by the owner's command.
const ExtraSourceCommand = "command"

// ExtraSourcePlexDiscover marks an ExtraClip whose direct MP4 comes from Plex Discover.
const ExtraSourcePlexDiscover = "plex_discover"

// ExtraClip is one playable clip attached to a catalogue title.
type ExtraClip struct {
	Key         core.RatingKey
	ParentKey   core.RatingKey
	ParentTitle string
	Title       string
	Subtype     string
	ExtraType   int
	Site        string
	SiteKey     string
	DiscoverKey string
	Language    string
	Official    bool
	PublishedAt time.Time
	Size        int
	Duration    time.Duration
	Source      string
}

// IsTrailer reports whether the extra can serve as a Cinema Trailer.
func (e ExtraClip) IsTrailer() bool { return e.Subtype == "trailer" || e.Subtype == "teaser" }

// Plex extra numbers indexed by their canonical subtype. Clip and teaser
// share their wire numbers with music videos and trailers respectively.
var plexExtraSubtypes = [...]string{
	"", "trailer", "deletedScene", "interview", "musicVideo", "behindTheScenes",
	"sceneOrSample", "liveMusicVideo", "lyricMusicVideo", "concert", "featurette",
	"short", "other",
}

// PlexExtraSubtype interprets a provider subtype, falling back to Discover's
// numeric dialect when the provider omits a recognized subtype.
func PlexExtraSubtype(subtype string, number int) string {
	subtype = strings.TrimSpace(subtype)
	for _, alias := range []string{"teaser", "clip"} {
		if strings.EqualFold(subtype, alias) {
			return alias
		}
	}
	for _, kind := range plexExtraSubtypes[1:] {
		if strings.EqualFold(subtype, kind) {
			return kind
		}
	}
	if number > 0 && number < len(plexExtraSubtypes) {
		return plexExtraSubtypes[number]
	}
	return "clip"
}

// PlexExtraType encodes a known subtype, or preserves the numeric type
// supplied by an extension for an unrecognized subtype.
func PlexExtraType(subtype string, fallback int) int {
	switch subtype {
	case "teaser":
		return 1
	case "clip":
		return 4
	}
	for i, kind := range plexExtraSubtypes[1:] {
		if kind == subtype {
			return i + 1
		}
	}
	return fallback
}

// MatchesPlexExtraTypes also accepts Ether's legacy client filter aliases.
// Types 3 and 6 still select Discover interviews and scenes, respectively.
func (e ExtraClip) MatchesPlexExtraTypes(wanted map[int]bool) bool {
	return wanted[PlexExtraType(e.Subtype, e.ExtraType)] ||
		(e.Subtype == "behindTheScenes" && wanted[3]) ||
		(e.Subtype == "featurette" && wanted[6])
}

// ResolvedExtra is a playable location for an extra clip.
type ResolvedExtra struct {
	URL       string
	LocalPath string // complete local MP4 prepared by the extras service
	Headers   map[string]string
	Expires   time.Time
	Container string
}

// Input returns the ffmpeg input.
func (r ResolvedExtra) Input() string {
	if r.LocalPath != "" {
		return r.LocalPath
	}
	return r.URL
}
