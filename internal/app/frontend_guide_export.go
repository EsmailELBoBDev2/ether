package app

import (
	"context"
	"strconv"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend"
)

func (s surfaceLiveTV) ExportGuide(ctx context.Context, v *frontend.Viewer, device frontend.Device, from, until time.Time) ([]frontend.LiveChannel, []frontend.LiveProgramme, error) {
	if !s.appsOffered() {
		return nil, nil, nil
	}
	ctx = s.withApp(frontend.WithRequestMemo(ctx))
	viewer, err := s.viewer(ctx, v)
	if err != nil {
		return nil, nil, err
	}
	s.app.livetv.NoteClientActivity()
	channels, programmes, err := s.app.livetv.ExportGuide(ctx, viewer, from, until)
	if err != nil {
		return nil, nil, err
	}
	channelRows := make([]frontend.LiveChannel, 0, len(channels))
	for _, c := range channels {
		row := frontend.LiveChannel{ID: c.ID, Name: c.Name}
		if s.channelArtwork != nil {
			if image := s.channelArtwork(viewer, c); image.Path != "" {
				row.Images = []frontend.Image{image}
			}
		}
		channelRows = append(channelRows, row)
	}

	airings := make([]frontend.LiveProgramme, 0, len(programmes))
	keys := make([]core.RatingKey, 0)
	seen := make(map[core.RatingKey]bool)
	for _, p := range programmes {
		row := frontend.LiveProgramme{ID: p.ID, ChannelID: p.ChannelID, Start: p.Start, End: p.End, Item: p.Item.Key, Title: p.Item.Title, Summary: p.Item.Summary, EpisodeTitle: p.Item.EpisodeTitle, Rating: p.Item.Rating, Season: p.Item.Season, Episode: p.Item.Episode}
		if s.programmeArtwork != nil {
			row.Images = s.programmeArtwork(viewer, p)
		}
		if row.Item != 0 && !seen[row.Item] {
			seen[row.Item] = true
			keys = append(keys, row.Item)
		}
		airings = append(airings, row)
	}
	var titles map[core.RatingKey]core.Title
	if s.surface == "m3u" && s.app.catalog != nil && len(keys) > 0 {
		titles, err = s.app.catalog.CachedPolicyRows(ctx, keys)
		if err != nil {
			return nil, nil, err
		}
	}
	var images map[core.RatingKey][]frontend.Image
	if s.guideArtwork != nil && len(keys) > 0 {
		imageKeys := make([]core.RatingKey, 0, len(keys))
		clear(seen)
		for _, p := range airings {
			if (p.Item.IsTitleKey() || p.Item.IsPluginKey() || p.Item.Kind() == core.KindEpisode || p.Item.Kind() == core.KindSeason) && len(p.Images) == 0 && !seen[p.Item] {
				imageKeys = append(imageKeys, p.Item)
				seen[p.Item] = true
			}
		}
		if len(imageKeys) > 0 {
			images, err = s.guideArtwork.ItemArtworkPage(frontend.WithoutArtworkMetadata(ctx), viewer, device, imageKeys)
			if err != nil {
				return nil, nil, err
			}
		}
	}
	for i := range airings {
		p := &airings[i]
		if t, ok := titles[p.Item]; ok {
			if p.EpisodeTitle == "" && t.Type == core.TypeEpisode {
				p.EpisodeTitle = t.Title
			}
			if p.Season == 0 {
				p.Season = t.Season
			}
			if p.Episode == 0 {
				p.Episode = t.Episode
			}
		}
		if len(p.Images) == 0 {
			p.Images = images[p.Item]
		} else if s.surface == "m3u" || p.ID != p.ChannelID+"-"+strconv.FormatInt(p.Start.UnixMilli(), 10) || p.Start.UnixMilli() <= 0 {
			// Airing descriptors are scoped to channel and start. M3U's
			// programme icons use only the title-scoped artwork URL.
			p.Images = nil
		}
	}
	return channelRows, airings, nil
}
