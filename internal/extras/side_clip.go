package extras

import (
	"context"
	"errors"

	"github.com/braedonsaunders/ether/internal/config"
)

// ErrSideClipInvalid is a side clip request that does not name a YouTube video.
var ErrSideClipInvalid = errors.New("side clip: not a YouTube video id")

// SideClipCacheMaxBytes bounds the side clip cache, which is separate from
// the trailer cache so clips and trailers never evict each other.
const SideClipCacheMaxBytes int64 = 256 << 20

// SideClipConfig is the extras configuration a side clip service runs with:
// the owner's resolver (yt-dlp) and timeouts, its own cache bound, and on
// whether or not trailers are, since a viewer chose the clip themself.
func SideClipConfig(c config.Extras) config.Extras {
	c.Enabled = true
	c.TrailerCacheMaxBytes = SideClipCacheMaxBytes
	return c
}

// SideClip fills (or reuses) the cached MP4 of one YouTube video through the
// same yt-dlp fetch and bounded cache trailers use. The download runs
// detached: when ctx ends first the result is ErrCachePreparing and a later
// call finds the finished file.
func (s *Service) SideClip(ctx context.Context, videoID string) (CachedTrailer, error) {
	if !ValidateSiteKey("YouTube", videoID) {
		return CachedTrailer{}, ErrSideClipInvalid
	}
	cached, err := s.cachedExtra(ctx, Extra{Title: "Side clip", Subtype: "clip", Site: "YouTube", SiteKey: videoID, Source: SourceCommand}, true)
	if err != nil && ctx.Err() != nil {
		return CachedTrailer{}, ErrCachePreparing
	}
	return cached, err
}
