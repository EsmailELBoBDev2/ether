package state

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

func init() {
	store.Register("state_fresh_titles", 1, `CREATE TABLE state_fresh_titles (
 key BIGINT PRIMARY KEY, kind INTEGER NOT NULL, tmdb BIGINT NOT NULL, tvdb BIGINT NOT NULL,
 imdb TEXT NOT NULL, season INTEGER NOT NULL, episode INTEGER NOT NULL
);`)
}

type FreshTitle struct {
	Key             core.RatingKey
	Kind            core.KeyKind
	TMDB, TVDB      int64
	IMDb            string
	Season, Episode int
}

// FreshTitles collects identity for every key that has viewer state, including
// history projections and titles whose catalogue details have gone cold.
func FreshTitles(ctx context.Context, tx *sql.Tx) ([]FreshTitle, error) {
	rows, err := tx.QueryContext(ctx, `
WITH watched AS (
 SELECT rating_key AS key FROM state_watch UNION SELECT rating_key FROM state_history
 UNION SELECT rating_key FROM state_lifetime_events UNION SELECT item_key FROM state_continue_hidden
)
SELECT w.key, COALESCE(t.tmdb_id,0), COALESCE(t.tvdb,0), COALESCE(t.imdb,''),
 COALESCE(a.season,t.season,0), COALESCE(a.episode,t.episode,0),
 COALESCE(a.show_key,NULLIF(t.show_key,0),s.key,0), COALESCE(NULLIF(s.tmdb_id,0),t.show_tmdb,0),
 COALESCE(s.tvdb,0), COALESCE(s.imdb,'')
FROM watched w
LEFT JOIN catalog_titles t ON t.key=w.key
LEFT JOIN catalog_allocated_child a ON a.key=w.key
LEFT JOIN catalog_titles s ON s.key=COALESCE(NULLIF(a.show_key,0),NULLIF(t.show_key,0),`+store.CatalogShowKeySQL("w.key", "NULL")+`)
WHERE w.key>0`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var titles []FreshTitle
	for rows.Next() {
		var f FreshTitle
		var show core.RatingKey
		var showTMDB, showTVDB int64
		var showIMDb string
		if err := rows.Scan(&f.Key, &f.TMDB, &f.TVDB, &f.IMDb, &f.Season, &f.Episode, &show, &showTMDB, &showTVDB, &showIMDb); err != nil {
			return nil, err
		}
		f.Kind = f.Key.Kind()
		switch f.Kind {
		case core.KindEpisode, core.KindSeason:
			f.TMDB, f.TVDB, f.IMDb = showTMDB, showTVDB, showIMDb
			if !f.Key.Allocated() {
				f.TMDB, f.Season, f.Episode = f.Key.TMDB(), f.Key.Season(), f.Key.Episode()
			} else if f.TMDB == 0 && !show.Allocated() {
				f.TMDB = show.TMDB()
			}
		case core.KindMovie, core.KindShow:
			if !f.Key.Allocated() && f.TMDB == 0 {
				f.TMDB = f.Key.TMDB()
			}
		}
		titles = append(titles, f)
	}
	return titles, rows.Err()
}

// ParkFreshTitles reserves a disjoint key space for old allocated, local and
// plugin keys. Packed TMDB keys are already stable and can resume lazily.
func ParkFreshTitles(ctx context.Context, db *sql.DB, titles []FreshTitle) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `CREATE TEMP TABLE fresh_key_move (old_key BIGINT PRIMARY KEY, new_key BIGINT NOT NULL)`); err != nil {
		return err
	}
	var parked int64
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MIN(key),0) FROM state_fresh_titles WHERE key<0`).Scan(&parked); err != nil {
		return err
	}
	for _, f := range titles {
		key := f.Key
		if f.Key.Allocated() || f.Kind < core.KindMovie || f.Kind > core.KindEpisode {
			parked--
			key = core.RatingKey(parked)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO state_fresh_titles(key,kind,tmdb,tvdb,imdb,season,episode)
 VALUES(?,?,?,?,?,?,?) ON CONFLICT(key) DO NOTHING`, key, f.Kind, f.TMDB, f.TVDB, f.IMDb, f.Season, f.Episode); err != nil {
			return err
		}
		if key != f.Key {
			if _, err := tx.ExecContext(ctx, `INSERT INTO fresh_key_move VALUES (?,?)`, f.Key, key); err != nil {
				return err
			}
		}
	}
	for table, column := range map[string]string{
		"state_watch": "rating_key", "state_history": "rating_key", "state_history_events": "rating_key",
		"state_lifetime_events": "rating_key", "state_history_rank": "rating_key", "state_continue_hidden": "item_key",
	} {
		query := fmt.Sprintf("UPDATE %[1]s SET %[2]s=m.new_key FROM fresh_key_move m WHERE %[1]s.%[2]s=m.old_key", table, column)
		if _, err := tx.ExecContext(ctx, query); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `DROP TABLE fresh_key_move`); err != nil {
		return err
	}
	return tx.Commit()
}

// AttachFreshTitles reuses the title-rematch transaction so history rollups
// and Continue Watching dismissals move with the underlying playback state.
func AttachFreshTitles(ctx context.Context, db *sql.DB) (bool, error) {
	var pending bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM state_fresh_titles)`).Scan(&pending); err != nil || !pending {
		return pending, err
	}
	const external = `(f.tmdb>0 AND f.tmdb=p.tmdb_id OR f.tvdb>0 AND f.tvdb=p.tvdb OR f.imdb<>'' AND f.imdb=p.imdb)
 AND (f.tmdb=0 OR p.tmdb_id=0 OR f.tmdb=p.tmdb_id)
 AND (f.tvdb=0 OR p.tvdb=0 OR f.tvdb=p.tvdb)
 AND (f.imdb='' OR p.imdb='' OR f.imdb=p.imdb)`
	rows, err := db.QueryContext(ctx, `
WITH possible AS (
 SELECT f.key,p.key AS target FROM state_fresh_titles f JOIN catalog_titles p ON (`+external+`)
 WHERE (f.kind=1 AND p.type='movie') OR (f.kind=2 AND p.type='show')
 UNION
 SELECT f.key,c.key FROM state_fresh_titles f JOIN catalog_titles p ON p.type='show' AND (`+external+`)
 JOIN catalog_titles c ON c.show_key=p.key AND c.season=f.season AND c.episode=f.episode
 WHERE (f.kind=3 AND c.type='season') OR (f.kind=4 AND c.type='episode')
)
SELECT p.key, MIN(p.target), f.kind FROM possible p JOIN state_fresh_titles f ON f.key=p.key GROUP BY p.key,f.kind HAVING COUNT(*)=1`)
	if err != nil {
		return true, err
	}
	var matches [][3]int64
	for rows.Next() {
		var m [3]int64
		if err := rows.Scan(&m[0], &m[1], &m[2]); err != nil {
			rows.Close()
			return true, err
		}
		matches = append(matches, m)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return true, err
	}
	for _, m := range matches {
		if err := attachFreshTitle(ctx, db, m[0], m[1], core.KeyKind(m[2])); err != nil {
			return true, err
		}
	}
	return true, nil
}

func attachFreshTitle(ctx context.Context, db *sql.DB, key, target int64, kind core.KeyKind) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	r, err := tx.ExecContext(ctx, `DELETE FROM state_fresh_titles WHERE key=?`, key)
	if err != nil {
		return err
	}
	n, err := r.RowsAffected()
	if err != nil || n == 0 {
		return err
	}
	if err := rekeyTitle(ctx, tx, []core.TitleKeyRange{{First: key, Last: key, Delta: target - key}}, kind); err != nil {
		return err
	}
	return tx.Commit()
}
