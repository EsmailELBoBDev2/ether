package dvr

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

// Guide supplies the airings one user may record: the channels they can
// see, from the Live TV guide.
type Guide interface {
	DVRGuide(ctx context.Context, userID int64, from, until time.Time) ([]Programme, error)
}

// Planner expands every user's rules into jobs. The Live TV service runs it
// after a guide refresh, after a rule changes and on a timer.
type Planner struct {
	Store    *Store
	Guide    Guide
	Location *time.Location
	Now      func() time.Time
}

// lookback keeps recent jobs in an expansion so an episode just recorded,
// failed or skipped is not scheduled again at a nearby airing.
const lookback = 48 * time.Hour

// Run expands all rules. A user whose guide cannot be read is left as it
// is; the error is returned after the other users are planned.
func (p *Planner) Run(ctx context.Context) (Plan, error) {
	now := time.Now()
	if p.Now != nil {
		now = p.Now()
	}
	rules, err := p.Store.Rules(ctx, 0)
	if err != nil {
		return Plan{}, err
	}
	byUser := map[int64][]Rule{}
	for _, r := range rules {
		byUser[r.UserID] = append(byUser[r.UserID], r)
	}
	pending, err := p.Store.pendingOneOffUsers(ctx, now)
	if err != nil {
		return Plan{}, err
	}
	for _, u := range pending {
		if _, ok := byUser[u]; !ok {
			byUser[u] = nil
		}
	}
	users := make([]int64, 0, len(byUser))
	for u := range byUser {
		users = append(users, u)
	}
	sort.Slice(users, func(i, j int) bool { return users[i] < users[j] })
	var total Plan
	var firstErr error
	for _, u := range users {
		plan, err := p.runUser(ctx, now, u, byUser[u])
		if err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("dvr: plan user %d: %w", u, err)
			}
			continue
		}
		total.Insert = append(total.Insert, plan.Insert...)
		total.Update = append(total.Update, plan.Update...)
	}
	return total, firstErr
}

func (p *Planner) runUser(ctx context.Context, now time.Time, userID int64, rules []Rule) (Plan, error) {
	from, until := now.Add(-12*time.Hour), now.Add(Horizon)
	jobs, err := p.Store.Jobs(ctx, JobQuery{UserID: userID, From: now.Add(-lookback), Until: until})
	if err != nil {
		return Plan{}, err
	}
	var guide []Programme
	if scoped, ok := p.Guide.(interface {
		DVRGuideForChannels(context.Context, int64, time.Time, time.Time, []string) ([]Programme, error)
	}); ok {
		ids := planChannels(rules, jobs)
		if ids == nil || len(ids) > 0 {
			guide, err = scoped.DVRGuideForChannels(ctx, userID, from, until, ids)
		}
	} else {
		guide, err = p.Guide.DVRGuide(ctx, userID, from, until)
	}
	if err != nil {
		return Plan{}, err
	}
	recorded := make(map[string]bool)
	var lookupErr error
	plan := expand(now, p.Location, rules, guide, jobs, func(key string) bool {
		if found, checked := recorded[key]; checked {
			return found
		}
		if lookupErr != nil {
			return false
		}
		found, err := p.Store.HasRecording(ctx, userID, key)
		lookupErr = err
		recorded[key] = found
		return found
	})
	if lookupErr != nil {
		return Plan{}, lookupErr
	}
	if plan.Empty() {
		return plan, nil
	}
	return plan, p.Store.apply(ctx, userID, now, &plan)
}

// apply writes one plan in a transaction serialized with that viewer's live
// recording requests. Updates only touch jobs that are still pending (or
// skipped by the planner), so a job the recorder started meanwhile is left alone.
func (s *Store) apply(ctx context.Context, userID int64, now time.Time, plan *Plan) error {
	tx, err := s.lockViewerRequests(ctx, userID)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	inserted := plan.Insert[:0]
	for i := range plan.Insert {
		j := &plan.Insert[i]
		var exists int
		err := tx.QueryRowContext(ctx, `SELECT 1 FROM livetv_dvr_jobs WHERE user_id=? AND channel_id=? AND start_ms=?
AND status IN ('scheduled','conflict','recording') LIMIT 1`, j.UserID, j.Programme.ChannelID, j.Programme.Start.UnixMilli()).Scan(&exists)
		if err == nil {
			continue
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err := insertJob(ctx, tx, now, j, true); err != nil {
			return err
		}
		inserted = append(inserted, *j)
	}
	plan.Insert = inserted
	kept := plan.Update[:0]
	for i := range plan.Update {
		j := &plan.Update[i]
		if err := s.lockJobLease(ctx, tx, j.ID); err != nil {
			return err
		}
		var status string
		if err := tx.QueryRowContext(ctx, `SELECT status FROM livetv_dvr_jobs WHERE id=?`, j.ID).Scan(&status); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			return err
		}
		if st := JobStatus(status); !st.Pending() && st != JobSkipped {
			continue
		}
		if err := updateJob(ctx, tx, s.now(), j, store.ClockMillisSQL(store.DialectOf(s.db)), JobStatus(status)); err != nil {
			if errors.Is(err, core.ErrNotFound) {
				continue
			}
			return err
		}
		kept = append(kept, *j)
	}
	plan.Update = kept
	return tx.Commit()
}

func (s *Store) pendingOneOffUsers(ctx context.Context, now time.Time) ([]int64, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT user_id FROM livetv_dvr_jobs WHERE rule_id='' AND status IN (?,?) AND end_ms>?`, string(JobScheduled), string(JobConflict), now.UnixMilli())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var u int64
		if err := rows.Scan(&u); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// planChannels returns nil for a rule that can match any channel and an
// empty slice when no guide data is needed.
func planChannels(rules []Rule, jobs []Job) []string {
	channels := map[string]bool{}
	for _, rule := range rules {
		if !rule.Enabled {
			continue
		}
		if rule.ChannelID == "" {
			return nil
		}
		channels[rule.ChannelID] = true
	}
	for _, job := range jobs {
		if job.RuleID == "" && job.Status.Pending() {
			channels[job.Programme.ChannelID] = true
		}
	}
	ids := make([]string, 0, len(channels))
	for id := range channels {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}
