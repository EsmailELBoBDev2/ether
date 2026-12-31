package frontend

import "context"

// PlexFilmPlan is the part of the sealed film record only Plex understands.
// Part is a local URL path. No account token, input URL or media is saved.
type PlexFilmPlan struct {
	StreamToken, ReadToken           string
	Subtitle                         int
	ManualSubtitle, SubtitleSet, MDE bool
	Part, Selector                   string
	Media                            int64
}

// PlexFilm describes an existing play. Looking one up never starts anything.
type PlexFilm struct {
	PlexFilmPlan
	ID, PlaybackID, ClientID, Alias, Release string
	ViewerID                                 int64
	Item                                     RatingKey
	Format                                   StreamFormat
	Caps                                     ClientCaps
	Options                                  DecideOptions
	Request                                  HLSRequest
}

// PlexFilms is available only to the Plex adapter. Resume requires the same
// authorized opening even when the client chooses the public ID again.
type PlexFilms interface {
	SavePlexFilm(context.Context, string, string, PlexFilmPlan, HLSRequest, HLSSession) error
	PlexFilm(context.Context, string, int64, string, string, string) (PlexFilm, error)
	ResumePlexFilm(context.Context, SessionAccess, PlexFilm, string, int64) (*PlaySession, error)
	PlexFilmHere(context.Context, string, string) (managed, readable bool)
}
