package dvr

import (
	"context"
	"database/sql"
	"encoding/json"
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
		if err == nil && plan.stale {
			var current []Rule
			current, err = p.Store.Rules(ctx, u)
			if err == nil {
				plan, err = p.runUser(ctx, now, u, current)
				if err == nil && plan.stale {
					err = errors.New("recording schedule changed")
				}
			}
		}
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

// apply revalidates the sources and settles the final occupancy while holding
// the viewer lock shared with explicit recording requests.
func (s *Store) apply(ctx context.Context, userID int64, now time.Time, plan *Plan) error {
	intents := plan.intents
	if intents == nil {
		return nil
	}
	tx, err := s.lockViewerRequests(ctx, userID)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	stale := func() error {
		*plan = Plan{stale: true}
		return nil
	}
	if err := s.checkPlanRules(ctx, tx, userID, intents); err != nil {
		if errors.Is(err, core.ErrNotFound) {
			return stale()
		}
		return err
	}
	occupants, err := readScheduleSlots(ctx, tx, userID, intents)
	if err != nil {
		return err
	}
	ids := make(map[string]bool)
	for _, jobs := range [][]Job{intents.sources, occupants} {
		for _, job := range jobs {
			ids[job.ID] = true
		}
	}
	ordered := make([]string, 0, len(ids))
	for id := range ids {
		ordered = append(ordered, id)
	}
	sort.Strings(ordered)
	for _, id := range ordered {
		if err := s.lockJobLease(ctx, tx, id); err != nil {
			return err
		}
	}

	for i, source := range intents.sources {
		var data string
		err := tx.QueryRowContext(ctx, `SELECT data FROM livetv_dvr_jobs
WHERE id=? AND user_id=? AND NOT EXISTS
(SELECT 1 FROM livetv_dvr_leases WHERE job_id=livetv_dvr_jobs.id AND until_ms>?)`,
			source.ID, userID, s.now().UnixMilli()).Scan(&data)
		if errors.Is(err, sql.ErrNoRows) {
			return stale()
		}
		if err != nil {
			return err
		}
		var current Job
		if err := json.Unmarshal([]byte(data), &current); err != nil {
			return err
		}
		if !sameScheduleRevision(current, source) ||
			(!current.Status.Pending() && !revivable(current)) ||
			(current.RuleID != "" && intents.update[i].RuleID != current.RuleID) {
			return stale()
		}
	}
	occupants, err = readScheduleSlots(ctx, tx, userID, intents)
	if err != nil {
		return err
	}
	insert, update := reconcileSchedule(intents, occupants)
	currentStatus := make(map[string]JobStatus, len(intents.sources))
	for _, source := range intents.sources {
		currentStatus[source.ID] = source.Status
	}
	for i := range update {
		j := &update[i]
		if err := updateJob(ctx, tx, s.now(), j, store.ClockMillisSQL(store.DialectOf(s.db)), currentStatus[j.ID]); err != nil {
			if errors.Is(err, core.ErrNotFound) {
				return stale()
			}
			return err
		}
	}
	inserted := insert[:0]
	for i := range insert {
		ok, err := insertJob(ctx, tx, now, &insert[i], true)
		if err != nil {
			return err
		}
		if ok {
			inserted = append(inserted, insert[i])
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	*plan = Plan{Insert: inserted, Update: update}
	return nil
}

// Lock rules before jobs so a rule edit or deletion either wins before
// validation or runs after reconciliation commits.
func (s *Store) checkPlanRules(ctx context.Context, tx *sql.Tx, userID int64, intents *scheduleIntents) error {
	needed := map[string]bool{}
	for _, jobs := range [][]Job{intents.update, intents.insert} {
		for _, job := range jobs {
			if job.RuleID != "" {
				needed[job.RuleID] = true
			}
		}
	}
	rules := append([]Rule(nil), intents.rules...)
	sort.Slice(rules, func(i, j int) bool { return rules[i].ID < rules[j].ID })
	for _, source := range rules {
		if !needed[source.ID] {
			continue
		}
		var data string
		err := tx.QueryRowContext(ctx, `SELECT data FROM livetv_dvr_rules WHERE id=? AND user_id=?`+
			store.ForUpdate(store.DialectOf(s.db)), source.ID, userID).Scan(&data)
		if errors.Is(err, sql.ErrNoRows) {
			return core.ErrNotFound
		}
		if err != nil {
			return err
		}
		var current Rule
		if err := json.Unmarshal([]byte(data), &current); err != nil {
			return err
		}
		if !sameScheduleRevision(current, source) {
			return core.ErrNotFound
		}
		delete(needed, source.ID)
	}
	if len(needed) != 0 {
		return core.ErrNotFound
	}
	return nil
}

// Compare the stored values as well as their timestamps. Two edits can share
// an Updated value, especially when a clock only has millisecond precision.
func sameScheduleRevision[T Job | Rule](a, b T) bool {
	before, err := json.Marshal(a)
	if err != nil {
		return false
	}
	after, err := json.Marshal(b)
	return err == nil && string(before) == string(after)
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
