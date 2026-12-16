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
		PRIMARY KEY(user_id, channel_id)
	);`)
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
