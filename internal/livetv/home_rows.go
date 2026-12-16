package livetv

import (
	"context"
	"math"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/braedonsaunders/ether/internal/core"
)

type homeAiring struct {
	channel string
	start   time.Time
	score   float64
}

// HomeLiveRows reads the shortlists produced by the availability worker.
// Membership is rechecked against the current airing and viewer policy.
func (s *Service) HomeLiveRows(ctx context.Context, u *core.User, now, until time.Time, limit int) (map[string]HomeLiveRow, error) {
	limit = min(max(limit, 1), homeChannelLimit)
	snapshot := s.appAvailabilityFor(ctx, u)
	favorites, err := s.favoriteHomeIDs(ctx, u, limit)
	if err != nil {
		return nil, err
	}
	out := make(map[string]HomeLiveRow, len(snapshot.liveRows)+1)
	ids := slices.Clone(favorites)
	seen := make(map[string]bool)
	for _, id := range ids {
		seen[id] = true
	}
	for _, row := range snapshot.liveRows {
		for _, a := range row[:min(limit, len(row))] {
			if !seen[a.channel] {
				seen[a.channel] = true
				ids = append(ids, a.channel)
			}
		}
	}
	cs, ps, err := s.OnNowForIDs(ctx, u, now, until, ids)
	if err != nil {
		return nil, err
	}
	channels := make(map[string]Channel, len(cs))
	programmes := make(map[string][]Programme, len(cs))
	current := make(map[string]time.Time, len(cs))
	for _, c := range cs {
		channels[c.ID] = c
	}
	for _, p := range ps {
		if p.Item.Slate != "" {
			continue
		}
		programmes[p.ChannelID] = append(programmes[p.ChannelID], p)
		if !p.Start.After(now) && p.End.After(now) {
			current[p.ChannelID] = p.Start
		}
	}
	appendChannel := func(kind, id string, start time.Time) {
		nowStart, ok := current[id]
		if _, allowed := channels[id]; !allowed || !ok || !start.IsZero() && !nowStart.Equal(start) {
			return
		}
		row := out[kind]
		row.Channels = append(row.Channels, channels[id])
		row.Programmes = append(row.Programmes, programmes[id]...)
		out[kind] = row
	}
	for _, id := range favorites {
		appendChannel(core.LiveHomeFavourites, id, time.Time{})
	}
	for kind, row := range snapshot.liveRows {
		for _, a := range row[:min(limit, len(row))] {
			appendChannel(kind, a.channel, a.start)
		}
	}
	if !snapshot.liveHistory && len(out[core.LiveHomeTrending].Channels) > 0 {
		row := out[core.LiveHomeTrending]
		row.TrendingFallback = true
		out[core.LiveHomeForYou] = row
	}
	return out, nil
}

type HomeLiveRow struct {
	Channels         []Channel
	Programmes       []Programme
	TrendingFallback bool
}

func (s *Service) favoriteHomeIDs(ctx context.Context, u *core.User, limit int) ([]string, error) {
	if u == nil || u.ID <= 0 {
		return nil, nil
	}
	rows, err := s.o.DB.QueryContext(ctx, `SELECT channel_id FROM livetv_channel_favorites
		WHERE user_id=? AND favorite=1 ORDER BY channel_id LIMIT ?`, u.ID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// Live home ranking runs on the availability worker. It uses only the current
// programme from each channel and local, already matched metadata.
func (s *Service) rankLiveHome(ctx context.Context, u *core.User, channels []Channel, now time.Time) (map[string][]homeAiring, bool, error) {
	personal, genres, trending := s.liveHomeScores(ctx, u.ID, now)
	active := s.activeWatchedChannels()
	rows := make(map[string][]homeAiring)
	add := func(kind string, p Programme, score float64) {
		if score > 0 {
			rows[kind] = append(rows[kind], homeAiring{p.ChannelID, p.Start, score})
		}
	}
	groupNames := make(map[string][]string)
	_, groups := s.getOwnerGroupCacheState()
	for chunk := range slices.Chunk(channels, 96) {
		chunkCtx, ready, err := s.withOnNowVirtual(ctx, chunk)
		if err != nil {
			return nil, false, err
		}
		programmes, err := s.readProgrammesAt(chunkCtx, chunk, now, ready)
		if err != nil {
			return nil, false, err
		}
		keys := make([]core.RatingKey, 0, len(programmes))
		for _, p := range programmes {
			if key := liveHomeMetadataKey(p); key != 0 {
				keys = append(keys, key)
			}
		}
		var metadata map[core.RatingKey]core.Title
		if cache, ok := s.o.Catalog.(interface {
			CachedGetMany(context.Context, []core.RatingKey) (map[core.RatingKey]core.Title, error)
		}); ok && len(keys) > 0 {
			metadata, _ = cache.CachedGetMany(ctx, keys)
		}
		for index, c := range chunk {
			p, ok := programmes[index]
			if !ok || p.Start.After(now) || !p.End.After(now) || p.Item.Slate != "" {
				continue
			}
			p.ChannelID = c.ID
			if groups != nil {
				for _, g := range groups.memberships(c.SourceID, c.Group, c.ID) {
					groupNames[c.ID] = append(groupNames[c.ID], g.Name)
				}
			}
			tags := liveHomeTags(c, &p, groupNames[c.ID]...)
			personalScore := personal[c.ID]
			genreScore := 0.0
			for _, tag := range tags {
				genreScore = max(genreScore, genres[tag])
			}
			add(core.LiveHomeForYou, p, personalScore+0.35*genreScore)
			trendScore := trending[c.ID]
			if active[c.ID] {
				trendScore += float64((30 * time.Minute).Milliseconds())
			}
			add(core.LiveHomeTrending, p, trendScore)
			if t, ok := metadata[liveHomeMetadataKey(p)]; ok && (t.IDs.TMDB != 0 || t.IDs.TVDB != 0) {
				add("live-popular", p, t.Popularity)
				if t.VoteCount > 0 {
					add("live-top-rated", p, t.Rating)
				}
			}
			if p.Item.Premiere || p.Item.Live {
				add("live-new", p, 1)
			}
			for _, tag := range tags {
				switch tag {
				case "news", "sports", "events", "kids", "music", "talk":
					add("live-"+tag, p, 1)
				}
			}
		}
	}
	for kind, row := range rows {
		if (kind == "live-popular" || kind == "live-top-rated") && len(row) < 2 {
			delete(rows, kind)
			continue
		}
		slices.SortStableFunc(row, func(a, b homeAiring) int {
			switch {
			case a.score > b.score:
				return -1
			case a.score < b.score:
				return 1
			default:
				return strings.Compare(a.channel, b.channel)
			}
		})
		rows[kind] = slices.Clone(row[:min(homeChannelLimit, len(row))])
	}
	return rows, len(personal) > 0, nil
}

func liveHomeMetadataKey(p Programme) core.RatingKey {
	if p.Item.ShowKey != 0 {
		return p.Item.ShowKey
	}
	return p.Item.Key
}

func (s *Service) liveHomeScores(ctx context.Context, viewer int64, now time.Time) (map[string]float64, map[string]float64, map[string]float64) {
	channels := make(map[string]float64)
	genres := make(map[string]float64)
	trending := make(map[string]float64)
	hour := now.Unix() / 3600
	rows, err := s.o.DB.QueryContext(ctx, `SELECT channel_id,genres,hour,watched_ms FROM stats_live_home
		WHERE user_id=? AND hour BETWEEN ? AND ? AND watched_ms>0`, viewer, hour-30*24+1, hour)
	if err == nil {
		for rows.Next() {
			var channel, tags string
			var bucket, watched int64
			if rows.Scan(&channel, &tags, &bucket, &watched) == nil {
				score := float64(watched) * math.Exp2(-float64(hour-bucket)/(7*24))
				channels[channel] += score
				for _, tag := range strings.Split(tags, "\x1f") {
					if tag != "" {
						genres[tag] += score
					}
				}
			}
		}
		rows.Close()
	}
	rows, err = s.o.DB.QueryContext(ctx, `SELECT channel_id,SUM(watched_ms) FROM stats_live_home
		WHERE hour BETWEEN ? AND ? GROUP BY channel_id HAVING SUM(watched_ms)>0`, hour-7*24+1, hour)
	if err == nil {
		defer rows.Close()
		for rows.Next() {
			var channel string
			var watched int64
			if rows.Scan(&channel, &watched) == nil {
				trending[channel] = float64(watched)
			}
		}
	}
	return channels, genres, trending
}

func liveHomeTags(c Channel, p *Programme, groups ...string) []string {
	raw := append([]string{c.Group}, groups...)
	if p != nil {
		raw = append(raw, p.Item.Genres...)
	}
	out := make([]string, 0, len(raw))
	for _, genre := range raw {
		tag := strings.Join(strings.FieldsFunc(strings.ToLower(genre), func(r rune) bool {
			return !unicode.IsLetter(r) && !unicode.IsDigit(r)
		}), " ")
		if tag == "" || len(tag) > 80 {
			continue
		}
		out = append(out, tag)
		for _, word := range strings.Fields(tag) {
			switch word {
			case "sport", "sports", "ppv", "football", "soccer", "basketball", "cricket", "hockey", "baseball", "rugby", "motorsport", "boxing", "mma", "deportes", "desporto", "sportif":
				out = append(out, "sports")
			case "news", "noticias", "nachrichten", "actualités":
				out = append(out, "news")
			case "event", "events", "événements", "eventos":
				out = append(out, "events")
			case "kids", "children", "childrens", "cartoons", "infantil", "jeunesse", "kinder":
				out = append(out, "kids")
			case "music", "musique", "musik", "música":
				out = append(out, "music")
			case "talk", "talkshow", "talkshows":
				out = append(out, "talk")
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}
