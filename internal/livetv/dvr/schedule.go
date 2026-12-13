package dvr

import (
	"context"
	"database/sql"
)

type scheduleSlot struct {
	channel string
	startMS int64
}

func slotOf(j Job) scheduleSlot {
	return scheduleSlot{j.Programme.ChannelID, j.Programme.Start.UnixMilli()}
}

func occupiesSlot(j Job) bool {
	return j.Status.Pending() || j.Status == JobRecording
}

// activeSlotJobs is also used by explicit recording requests, which take the
// same viewer lock as reconciliation before looking up a reservation.
func activeSlotJobs(ctx context.Context, tx *sql.Tx, userID int64, slot scheduleSlot) ([]Job, error) {
	return queryJobs(ctx, tx, `SELECT data FROM livetv_dvr_jobs
WHERE user_id=? AND channel_id=? AND start_ms=? AND status IN ('scheduled','conflict','recording')
ORDER BY CASE WHEN status='recording' THEN 0 WHEN rule_id='' THEN 1 ELSE 2 END, id`,
		userID, slot.channel, slot.startMS)
}

// reconcileSchedule settles releases and destinations together. The caller
// supplies the live occupants, including jobs that the guide did not cover.
func reconcileSchedule(intents *scheduleIntents, occupants []Job) (insert, update []Job) {
	released := map[string]bool{}
	for i, next := range intents.update {
		prev := intents.sources[i]
		if occupiesSlot(prev) && (!occupiesSlot(next) || slotOf(prev) != slotOf(next)) {
			released[prev.ID] = true
		}
	}
	occupied := map[scheduleSlot]Job{}
	for _, job := range occupants {
		if !occupiesSlot(job) || released[job.ID] {
			continue
		}
		slot := slotOf(job)
		old, exists := occupied[slot]
		if !exists || (old.RuleID != "" && job.RuleID == "") {
			occupied[slot] = job
		}
	}

	// Explicit moves take precedence over rule jobs. If a move is blocked,
	// its original slot stays reserved and may block another explicit move.
	oneOffMoves := map[scheduleSlot]int{}
	blocked := map[int]bool{}
	var restore []int
	for i, next := range intents.update {
		prev := intents.sources[i]
		if next.RuleID != "" || !occupiesSlot(next) || slotOf(prev) == slotOf(next) {
			continue
		}
		slot := slotOf(next)
		_, taken := occupied[slot]
		_, moving := oneOffMoves[slot]
		if taken || moving {
			restore = append(restore, i)
		} else {
			oneOffMoves[slot] = i
		}
	}
	for len(restore) > 0 {
		i := restore[len(restore)-1]
		restore = restore[:len(restore)-1]
		blocked[i] = true
		prev := intents.sources[i]
		slot := slotOf(prev)
		occupied[slot] = prev
		if move, ok := oneOffMoves[slot]; ok {
			delete(oneOffMoves, slot)
			restore = append(restore, move)
		}
	}
	for slot, i := range oneOffMoves {
		occupied[slot] = intents.update[i]
	}

	for i, next := range intents.update {
		prev := intents.sources[i]
		if next.RuleID == "" {
			if !blocked[i] {
				update = append(update, next)
			}
			continue
		}
		slot := slotOf(next)
		if !occupiesSlot(next) || (occupiesSlot(prev) && slotOf(prev) == slot) {
			update = append(update, next)
			continue
		}
		if owner, taken := occupied[slot]; taken {
			if occupiesSlot(prev) {
				// Keep the rule's history at the old slot and point to the
				// job that will record this airing. A later plan can revive
				// the rule job if that coverage goes away.
				prev.Status, prev.Reason = JobSkipped, ReasonNotInGuide
				prev.CoveredByJobID = owner.ID
				update = append(update, prev)
			}
			continue
		}
		occupied[slot] = next
		update = append(update, next)
	}
	for _, job := range intents.insert {
		slot := slotOf(job)
		if _, taken := occupied[slot]; !taken {
			occupied[slot] = job
			insert = append(insert, job)
		}
	}
	return insert, update
}

// readScheduleSlots fetches only the slots a plan could change.
func readScheduleSlots(ctx context.Context, tx *sql.Tx, userID int64, intents *scheduleIntents) ([]Job, error) {
	slots := map[scheduleSlot]bool{}
	for _, jobs := range [][]Job{intents.sources, intents.update, intents.insert} {
		for _, job := range jobs {
			slots[slotOf(job)] = true
		}
	}
	var occupants []Job
	for slot := range slots {
		jobs, err := activeSlotJobs(ctx, tx, userID, slot)
		if err != nil {
			return nil, err
		}
		occupants = append(occupants, jobs...)
	}
	return occupants, nil
}
