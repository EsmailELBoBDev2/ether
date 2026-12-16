package service

import (
	"context"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend"
)

func (a Source) collectionCardEntries(ctx context.Context, req frontend.ArtworkRequest) ([]frontendArtworkEntry, bool, error) {
	c, bound := frontend.ArtworkCollection(ctx, req.Item)
	if !bound && a.CollectionCards != nil {
		viewer := req.Viewer
		if policy, ok := a.Visibility.Policy.(core.UserPolicySource); ok {
			viewer = policy.UserPolicy(viewer)
		}
		cards, err := a.CollectionCards(ctx, viewer, []core.RatingKey{req.Item})
		if err != nil {
			return nil, false, err
		}
		c = cards[req.Item]
	}
	if c == nil || !a.Visibility.CollectionAllowed(req.Viewer, c) {
		return nil, false, core.ErrNotFound
	}
	thumb := c.PosterPath
	if a.LandscapeThumb {
		thumb = c.BackdropPath
	}
	var entries []frontendArtworkEntry
	for _, image := range []struct{ kind, path string }{
		{frontend.ImageLogo, c.LogoPath}, {frontend.ImagePoster, c.PosterPath}, {frontend.ImageThumb, thumb}, {frontend.ImageBackdrop, c.BackdropPath},
	} {
		entry := frontendArtworkEntry{remotePath: image.path}
		source := image.path
		if c.GeneratedPoster && image.kind == frontend.ImagePoster {
			entry.element, entry.remotePath = "poster", ""
			source = "generated-network-poster\x00" + c.Title + "\x00" + image.path
		}
		if source == "" {
			continue
		}
		ref := artworkReference(req, image.kind, frontend.CollectionCardArtworkSubject+"\x00"+source+"\x00"+collectionStamp(c))
		entry.image = frontend.Image{Kind: image.kind, Path: ref, Tag: ref, Subject: frontend.CollectionCardArtworkSubject}
		entries = append(entries, entry)
	}
	return entries, true, nil
}
