package watchlist

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

// New episodes of watchlisted shows. watchlist_episodes records, per viewer
// and show, the episodes already handled (found or present when the show
// became available), so each newer episode is processed once.
// watchlist_episodes_alerts holds each episode's owner alert once for every
// viewer, node and restart: it is created in the same transaction that
// records the episode and stays pending (sent=0) until the alert is queued,
// so a failure or crash in between is retried rather than lost. Its own
// migration component keeps the numbering independent of the watchlist
// component's.
func init() {
	store.Register("watchlist_episodes", 1, `
CREATE TABLE watchlist_episodes(user_id INTEGER NOT NULL,item_key INTEGER NOT NULL,episode_key INTEGER NOT NULL,at INTEGER NOT NULL,PRIMARY KEY(user_id,item_key,episode_key));
CREATE TABLE watchlist_episodes_alerts(episode_key INTEGER PRIMARY KEY,label TEXT NOT NULL,at INTEGER NOT NULL,sent INTEGER NOT NULL DEFAULT 0,attempts INTEGER NOT NULL DEFAULT 0);
`)
	store.Register("watchlist_episodes", 2, `ALTER TABLE watchlist_episodes ADD COLUMN last_checked INTEGER;`)
}

const (
	// freshAiring is how long after an episode airs its release is looked
	// for more often, at freshAiringCheck instead of the check interval.
	freshAiring      = 48 * time.Hour
	freshAiringCheck = time.Hour
	// alertLease is how long a pass that took a pending alert may take to
	// queue it before another pass retries it.
	alertLease = 2 * time.Minute
	// alertAttempts bounds how often one alert is retried. With a plain
	// Notifier a retry after "queued but not marked sent" repeats the alert,
	// so this also bounds those repeats.
	alertAttempts = 5
)

// OnceNotifier queues an alert at most once per key, however often it is
// called (notify.Service implements it). With it, an episode alert is queued
// exactly once even when a crash or error interrupts marking it sent. A plain
// Notifier is still supported but then at least once: such a retry repeats
// the alert, at most alertAttempts more times.
type OnceNotifier interface {
	TitleAvailableOnce(ctx context.Context, key, title string) error
}

// releasedEpisodes returns the first playable candidate and all aired regular
// episodes allowed for this set. Specials can establish title availability
// when no regular episode is available.
func (s *Service) releasedEpisodes(ctx context.Context, u *core.User, t *core.Title) (*core.Title, []core.Title, error) {
	var episodes []core.Title
	var err error
	if t.Type == core.TypeSeason {
		episodes, err = s.o.Catalog.Children(ctx, t.Key)
	} else {
		episodes, err = s.o.Catalog.Grandchildren(ctx, t.Key)
	}
	if err != nil {
		return nil, nil, err
	}
	now := s.o.Now()
	var first, special *core.Title
	var regular []core.Title
	for i := range episodes {
		e := &episodes[i]
		if e.ContentRating == "" {
			e.ContentRating = t.ContentRating
		}
		e.Adult = e.Adult || t.Adult
		if !e.IsReleased(now) || !s.allowedForSet(u, e) {
			continue
		}
		if e.Season <= 0 {
			if special == nil || e.Episode < special.Episode {
				special = e
			}
			continue
		}
		if first == nil || episodeBefore(e, first) {
			first = e
		}
		if e.Episode > 0 {
			regular = append(regular, *e)
		}
	}
	if first == nil {
		first = special
	}
	return first, regular, nil
}

func episodeBefore(a, b *core.Title) bool {
	return a.Season < b.Season || (a.Season == b.Season && a.Episode < b.Episode)
}

// The zero episode key marks a set's completed baseline. For an already
// available title from an older version, seed episodes aired by the last
// availability transition, retaining any episode records already present.
func (s *Service) baselineEpisodes(ctx context.Context, tx *sql.Tx, userID int64, show core.RatingKey, episodes []core.Title, at time.Time) error {
	res, err := tx.ExecContext(ctx, `INSERT INTO watchlist_episodes(user_id,item_key,episode_key,at) VALUES(?,?,0,?) ON CONFLICT DO NOTHING`, userID, show, at.Unix())
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return err
	}
	for _, ep := range episodes {
		if ep.Released.After(at) {
			continue
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO watchlist_episodes(user_id,item_key,episode_key,at) VALUES(?,?,?,?) ON CONFLICT DO NOTHING`, userID, show, ep.Key, at.Unix()); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) episodeKnown(ctx context.Context, userID int64, show, episode core.RatingKey) (bool, error) {
	var known bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM watchlist_episodes WHERE user_id=? AND item_key=? AND episode_key=? AND last_checked IS NULL)`, userID, show, episode).Scan(&known)
	return known, err
}

func (s *Service) dueEpisodes(ctx context.Context, cfg Settings, userID int64, it Item, episodes []core.Title) ([]core.Title, bool, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT episode_key,last_checked FROM watchlist_episodes WHERE user_id=? AND item_key=?`, userID, it.Title.Key)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	state := make(map[core.RatingKey]sql.NullInt64)
	for rows.Next() {
		var key core.RatingKey
		var checked sql.NullInt64
		if err := rows.Scan(&key, &checked); err != nil {
			return nil, false, err
		}
		state[key] = checked
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	_, baselined := state[0]
	now := s.o.Now()
	var due []core.Title
	pending := false
	for _, ep := range episodes {
		last, recorded := state[ep.Key]
		if (recorded && !last.Valid) || (!baselined && !ep.Released.After(it.AvailableAt)) {
			continue
		}
		pending = true
		interval := time.Duration(cfg.CheckHours) * time.Hour
		if now.Sub(ep.Released) < freshAiring {
			interval = min(interval, freshAiringCheck)
		}
		if !recorded || now.Sub(time.Unix(last.Int64, 0)) >= interval {
			due = append(due, ep)
		}
	}
	if !baselined {
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return nil, false, err
		}
		defer tx.Rollback()
		if err := s.baselineEpisodes(ctx, tx, userID, it.Title.Key, episodes, it.AvailableAt); err != nil {
			return nil, false, err
		}
		if err := tx.Commit(); err != nil {
			return nil, false, err
		}
	}
	sort.Slice(due, func(i, j int) bool {
		a, b := state[due[i].Key].Int64, state[due[j].Key].Int64
		if a != b {
			return a < b
		}
		return episodeBefore(&due[i], &due[j])
	})
	return due, pending, nil
}

func (s *Service) newEpisode(ctx context.Context, cfg Settings, u *core.User, show, episode *core.Title) error {
	var userID int64
	if u != nil {
		userID = u.ID
	}
	return s.newEpisodeForSet(ctx, cfg, userID, u, show, episode)
}

// newEpisodeForSet looks for a release of an available show's pending episode.
// Once one is found, one transaction records the episode for the set and
// (with alerts on, the first time any watchlist finds it) creates its pending
// alert; the alert is then queued, and the episode prewarmed separately.
// Until a release exists the show is checked again on the next due pass.
func (s *Service) newEpisodeForSet(ctx context.Context, cfg Settings, userID int64, resolveUser *core.User, show, episode *core.Title) error {
	res, e := s.resolve(ctx, cfg, resolveUser, episode)
	if _, err := s.db.ExecContext(ctx, `UPDATE watchlist_items SET checked=? WHERE user_id=? AND item_key=?`, s.o.Now().Unix(), userID, show.Key); err != nil {
		return err
	}
	if e != nil || res == nil {
		_, err := s.db.ExecContext(ctx, `INSERT INTO watchlist_episodes(user_id,item_key,episode_key,at,last_checked)
			SELECT ?,?,?,0,? WHERE EXISTS(SELECT 1 FROM watchlist_items WHERE user_id=? AND item_key=? AND available>0)
			ON CONFLICT(user_id,item_key,episode_key) DO UPDATE SET last_checked=excluded.last_checked
			WHERE watchlist_episodes.last_checked IS NOT NULL AND watchlist_episodes.last_checked<excluded.last_checked`,
			userID, show.Key, episode.Key, s.o.Now().Unix(), userID, show.Key)
		return err
	}
	now := s.o.Now().Unix()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	rec, err := tx.ExecContext(ctx, `INSERT INTO watchlist_episodes(user_id,item_key,episode_key,at) VALUES(?,?,?,?)
		ON CONFLICT(user_id,item_key,episode_key) DO UPDATE SET at=excluded.at,last_checked=NULL
		WHERE watchlist_episodes.last_checked IS NOT NULL`, userID, show.Key, episode.Key, now)
	if err != nil {
		return err
	}
	if n, err := rec.RowsAffected(); err != nil || n == 0 {
		return err // recorded already, here or on another node
	}
	alert := false
	if cfg.Notify && s.o.Notifier != nil {
		res, err := tx.ExecContext(ctx, `INSERT INTO watchlist_episodes_alerts(episode_key,label,at) VALUES(?,?,?) ON CONFLICT(episode_key) DO NOTHING`, episode.Key, episodeLabel(show, episode), now)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		alert = n == 1
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if s.o.OnAvailable != nil {
		s.o.OnAvailable(ctx, userID, episode.Key)
	}
	if alert {
		if err := s.sendAlert(ctx, episode.Key, episodeLabel(show, episode), now); err != nil {
			return err
		}
	}
	if !s.o.ManagedWarming && cfg.Prewarm && s.o.Engine != nil {
		if e := s.prewarm(ctx, res); e != nil {
			s.o.Logger.Debug("watchlist: prewarm new episode", "episode", episode.Key, "err", e)
		}
	}
	return nil
}

// sendAlert queues a pending episode alert whose lease (its at) the caller
// holds, and marks it sent. A failed alert stays pending for retryAlerts.
func (s *Service) sendAlert(ctx context.Context, episode core.RatingKey, label string, at int64) error {
	var e error
	if once, ok := s.o.Notifier.(OnceNotifier); ok {
		e = once.TitleAvailableOnce(ctx, episodeOnceKey(episode), label)
	} else {
		e = s.o.Notifier.TitleAvailable(ctx, label)
	}
	if e != nil {
		s.o.Logger.Warn("watchlist: new episode alert failed; retrying later", "episode", episode, "err", e)
		return nil
	}
	_, err := s.db.ExecContext(ctx, `UPDATE watchlist_episodes_alerts SET sent=1 WHERE episode_key=? AND at=?`, episode, at)
	return err
}

// retryAlerts queues episode alerts left pending by a failed or interrupted
// pass, once their lease has expired, up to alertAttempts times. Taking the
// lease is a conditional update, so two passes never retry an alert at the
// same time; whether a retry can repeat an alert that was queued but not
// marked sent depends on the notifier (see OnceNotifier).
func (s *Service) retryAlerts(ctx context.Context) error {
	if s.o.Notifier == nil {
		return nil
	}
	now := s.o.Now().Unix()
	rows, err := s.db.QueryContext(ctx, `SELECT episode_key,label,at FROM watchlist_episodes_alerts WHERE sent=0 AND attempts<? AND at<=? ORDER BY at LIMIT 20`, alertAttempts, now-int64(alertLease/time.Second))
	if err != nil {
		return err
	}
	type pending struct {
		key   core.RatingKey
		label string
		at    int64
	}
	var ps []pending
	for rows.Next() {
		var p pending
		if err := rows.Scan(&p.key, &p.label, &p.at); err != nil {
			rows.Close()
			return err
		}
		ps = append(ps, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, p := range ps {
		lease := max(now, p.at+1)
		res, err := s.db.ExecContext(ctx, `UPDATE watchlist_episodes_alerts SET at=?,attempts=attempts+1 WHERE episode_key=? AND sent=0 AND at=?`, lease, p.key, p.at)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n == 1 {
			if err := s.sendAlert(ctx, p.key, p.label, lease); err != nil {
				return err
			}
		}
	}
	return nil
}

// episodeLabel names an episode in an alert: "Show S02E05 · Title".
func episodeLabel(show, episode *core.Title) string {
	name := show.Title
	if episode.ShowTitle != "" {
		name = episode.ShowTitle
	}
	label := fmt.Sprintf("%s S%02dE%02d", name, episode.Season, episode.Episode)
	if episode.Title != "" {
		label += " · " + episode.Title
	}
	return label
}
