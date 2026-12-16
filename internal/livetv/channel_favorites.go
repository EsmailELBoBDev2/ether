package livetv

import (
	"context"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

func init() {
	store.Register("livetv_channel_favorites", 1, `CREATE TABLE livetv_channel_favorites (
		user_id BIGINT NOT NULL,
		channel_id TEXT NOT NULL,
		favorite INTEGER NOT NULL,
        plex_favorite INTEGER NOT NULL DEFAULT 0,
		PRIMARY KEY(user_id, channel_id)
	);
 CREATE INDEX livetv_favorite_home ON livetv_channel_favorites(user_id,channel_id) WHERE favorite=1;`)
	store.RegisterViewerTable("livetv_channel_favorites", "livetv_channel_favorites", "user_id", store.ViewerMergeMove, "channel_id")
}

func (s *Service) ChannelFavorites(ctx context.Context, viewer *core.User) (map[string]bool, error) {
	if viewer == nil || viewer.ID <= 0 {
		return nil, nil
	}
	rows, err := s.o.DB.QueryContext(ctx, `SELECT channel_id, favorite FROM livetv_channel_favorites WHERE user_id=?`, viewer.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]bool)
	for rows.Next() {
		var id string
		var flag int
		if err := rows.Scan(&id, &flag); err != nil {
			return nil, err
		}
		out[id] = flag != 0
	}
	return out, rows.Err()
}

func (s *Service) SetChannelFavorite(ctx context.Context, viewer *core.User, id string, favorite bool) error {
	if viewer == nil || viewer.ID <= 0 {
		return core.ErrUnauthorized
	}
	if _, err := s.AllowedChannel(ctx, viewer, id); err != nil {
		return err
	}
	flag := 0
	if favorite {
		flag = 1
	}
	_, err := s.o.DB.ExecContext(ctx, `INSERT INTO livetv_channel_favorites(user_id,channel_id,favorite)
		VALUES(?,?,?) ON CONFLICT(user_id,channel_id) DO UPDATE SET favorite=excluded.favorite`, viewer.ID, id, flag)
	return err
}

// SyncPlexChannelFavorites applies changes in the cloud list. A local change
// survives a refresh until Plex changes the same channel again.
func (s *Service) SyncPlexChannelFavorites(ctx context.Context, viewer *core.User, ids []string) error {
	if viewer == nil || viewer.ID <= 0 {
		return core.ErrUnauthorized
	}
	tx, err := s.o.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `SELECT channel_id FROM livetv_channel_favorites WHERE user_id=? AND plex_favorite=1`, viewer.ID)
	if err != nil {
		return err
	}
	old := make(map[string]bool)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		old[id] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, id := range ids {
		if old[id] {
			delete(old, id)
			continue
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO livetv_channel_favorites(user_id,channel_id,favorite,plex_favorite)
            VALUES(?,?,1,1) ON CONFLICT(user_id,channel_id) DO UPDATE SET favorite=1, plex_favorite=1
            WHERE livetv_channel_favorites.plex_favorite=0`, viewer.ID, id); err != nil {
			return err
		}
	}
	for id := range old {
		if _, err := tx.ExecContext(ctx, `UPDATE livetv_channel_favorites SET favorite=0, plex_favorite=0 WHERE user_id=? AND channel_id=? AND plex_favorite=1`, viewer.ID, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}
