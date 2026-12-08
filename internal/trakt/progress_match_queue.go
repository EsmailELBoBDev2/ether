package trakt

import (
	"context"
	"encoding/json"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

// Give each section a share of the check's 100-row retry budget. The partial
// index supplies the batch in retry order without reading matched history.
const progressMatchBatch = 25

func (imp *progressImport) retryUnmatched(ctx context.Context, section progressSection, now time.Time) (int, error) {
	db, path := imp.client.db, section.path()
	rows, err := db.QueryContext(ctx, `SELECT trakt_id,match_data FROM trakt_progress_item
		WHERE user_id=? AND section=? AND rating_key=0 AND match_data<>''
		ORDER BY match_attempted,event_at,trakt_id LIMIT ?`, imp.userID, path, progressMatchBatch)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	type candidate struct {
		id   int64
		item progressItem
	}
	var batch []candidate
	for rows.Next() {
		var row candidate
		var data string
		if err := rows.Scan(&row.id, &data); err != nil {
			return 0, err
		}
		if err := json.Unmarshal([]byte(data), &row.item); err != nil {
			return 0, err
		}
		batch = append(batch, row)
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	rows.Close()

	imported := 0
	for _, row := range batch {
		title, err := imp.matchUnmatched(ctx, section, row.item)
		if err != nil {
			return imported, err
		}
		var key core.RatingKey
		if title != nil {
			key = title.Key
			n, err := imp.applyItem(ctx, section, row.item, title)
			imported += n
			if err != nil {
				return imported, err
			}
		}
		if err := imp.finishMatchAttempt(ctx, path, row.id, key, now.UnixNano()); err != nil {
			return imported, err
		}
	}
	return imported, nil
}

func (imp *progressImport) matchUnmatched(ctx context.Context, section progressSection, item progressItem) (*core.Title, error) {
	c := imp.client
	title, _, err := c.resolveProgress(ctx, section.media, item)
	if err != nil || title != nil || section.media != "episodes" {
		return title, err
	}
	ids := item.Episode.IDs
	if ids.TMDB <= 0 && ids.TVDB <= 0 && ids.IMDB == "" {
		return nil, nil
	}
	show, err := c.progressTitle(ctx, item.Show.IDs, core.TypeShow)
	if err != nil || show == nil || show.IDs.TMDB <= 0 {
		return nil, err
	}
	showID, season, episode := show.IDs.TMDB, item.Episode.Season, item.Episode.Number
	if season < 0 || season >= 1000 || episode < 0 || episode >= 10_000 {
		return nil, nil
	}
	key := core.EpisodeKey(showID, season, episode)
	if key.Kind() != core.KindEpisode || key.TMDB() != showID {
		return nil, nil
	}
	seasonKey := core.SeasonKey(showID, season)
	if !imp.seasons[seasonKey] {
		imp.seasons[seasonKey] = true
		c.progressCatalog.MaterializeEpisodeSeason(ctx, seasonKey)
	}
	title, err = c.progressTitle(ctx, ids, core.TypeEpisode)
	if err != nil || title != nil || ids.IMDB == "" && ids.TVDB <= 0 {
		return title, err
	}
	c.progressCatalog.MaterializeEpisodeIDs(ctx, key)
	return c.progressTitle(ctx, ids, core.TypeEpisode)
}

func (imp *progressImport) finishMatchAttempt(ctx context.Context, path string, id int64, key core.RatingKey, attempted int64) error {
	tx, err := imp.client.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := imp.guard(ctx, tx); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE trakt_progress_item SET rating_key=?, match_attempted=?,
		match_data=CASE WHEN ?=1 THEN match_data ELSE '' END
		WHERE user_id=? AND section=? AND trakt_id=? AND rating_key=0`,
		key, attempted, boolInt(key == 0), imp.userID, path, id); err != nil {
		return err
	}
	return tx.Commit()
}
