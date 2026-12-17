package vault

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/partids"
	"github.com/braedonsaunders/ether/internal/store"
)

func init() {
	const component = "vault_plex_parts"
	store.RegisterAfter(component, "vault", "plex_release_parts")
	store.Register(component, 1, "SELECT 1;")
	store.RegisterApply(component, 1, backfillVaultParts)
	store.RegisterRestore(component, func(ctx context.Context, _ *sql.Tx) (func(context.Context, *sql.Tx) error, error) {
		if store.RestoreSourceVersion(ctx, component) == 0 {
			return backfillVaultParts, nil
		}
		return nil, nil
	})
}

func backfillVaultParts(ctx context.Context, tx *sql.Tx) error {
	var after Key
	for {
		rows, err := tx.QueryContext(ctx, `SELECT key FROM vault_releases
				WHERE key>? AND dead=0 AND kind='usenet' AND NOT (`+pluginNZBKeyFilter+`)
				ORDER BY key LIMIT 200`, after)
		if err != nil {
			return err
		}
		keys, err := readVaultPartKeys(rows)
		if err != nil || len(keys) == 0 {
			return err
		}
		for _, key := range keys {
			if err := publishVaultParts(ctx, tx, key); err != nil {
				return err
			}
		}
		after = keys[len(keys)-1]
	}
}

func readVaultPartKeys(rows *sql.Rows) ([]Key, error) {
	defer rows.Close()
	var keys []Key
	for rows.Next() {
		var key Key
		if err := rows.Scan(&key); err != nil {
			return nil, err
		}
		keys = append(keys, key)
	}
	return keys, rows.Err()
}

// Store both the descriptor's base ID and the episode-specific IDs a
// standard episode search derives from the saved member coordinates.
func publishVaultParts(ctx context.Context, tx *sql.Tx, key Key) error {
	entry := Entry{Key: key, Kind: KindUsenet}
	var raw string
	var season, episode int
	err := tx.QueryRowContext(ctx, `SELECT catalog_key,title_type,tmdb,cache_id,info,season,episode
		FROM vault_releases WHERE key=? AND kind='usenet' AND NOT (`+pluginNZBKeyFilter+`)`, key).
		Scan(&entry.Binding.Key, &entry.Binding.Type, &entry.Binding.IDs.TMDB, &entry.CacheID, &raw, &season, &episode)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	// Invalid older metadata is already handled as empty by vault reads.
	_ = json.Unmarshal([]byte(raw), &entry.Info)
	release := ReleaseFor(entry)
	binding := entry.Binding
	if binding.Key.Kind() == core.KindMovie {
		return partids.Publish(ctx, tx, binding.Key, []string{release.ID})
	}
	if binding.Key.Kind() == core.KindEpisode {
		return publishVaultEpisodeParts(ctx, tx, binding.Key, release, season, episode)
	}
	rows, err := tx.QueryContext(ctx, `SELECT season,episode FROM vault_members WHERE key=? AND episode>0
		UNION SELECT season,episode FROM vault_member_episodes WHERE key=? AND episode>0
		UNION SELECT ?,? WHERE CAST(? AS BIGINT)>0`, key, key, season, episode, episode)
	if err != nil {
		return err
	}
	var coordinates []core.EpisodeNumber
	for rows.Next() {
		var ep core.EpisodeNumber
		if err := rows.Scan(&ep.Season, &ep.Episode); err != nil {
			rows.Close()
			return err
		}
		coordinates = append(coordinates, ep)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	tmdb := binding.IDs.TMDB
	if binding.Key.Kind() == core.KindShow && binding.Key.TMDB() > 0 {
		tmdb = binding.Key.TMDB()
	}
	if tmdb <= 0 {
		return nil
	}
	if binding.Type == core.TypeMovie || (binding.Type == "" && len(coordinates) == 0 && season == 0) {
		return partids.Publish(ctx, tx, core.MovieKey(tmdb), []string{release.ID})
	}
	for _, ep := range coordinates {
		if err := publishVaultEpisodeParts(ctx, tx, core.EpisodeKey(tmdb, ep.Season, ep.Episode), release, ep.Season, ep.Episode); err != nil {
			return err
		}
	}
	return nil
}

func publishVaultEpisodeParts(ctx context.Context, tx *sql.Tx, key core.RatingKey, release core.Release, season, episode int) error {
	ids := []string{release.ID}
	if episode > 0 && release.UsenetEpisodePack() {
		target := core.ReleaseTarget{Season: season, Episode: episode}
		ids = append(ids, core.TargetReleaseID(release.ID, target))
	}
	return partids.Publish(ctx, tx, key, ids)
}
