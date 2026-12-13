package dvr

import (
	"slices"
	"sort"
	"strings"
	"time"
)

// Reasons a job is skipped without the user asking. Only these are revived
// when the rule matches the airing again; a user's cancel stays.
const (
	ReasonCancelled    = "cancelled"
	ReasonRuleDisabled = "rule disabled"
	ReasonNotInGuide   = "no longer in the guide"
	ReasonRuleChanged  = "no longer matches the rule"
)

func revivable(j Job) bool {
	return j.Status == JobSkipped && (j.Reason == ReasonRuleDisabled || j.Reason == ReasonNotInGuide || j.Reason == ReasonRuleChanged)
}

// Matches reports whether an airing belongs to the rule. Weekday and time
// slot are read in loc, the server's wall clock.
func (r Rule) Matches(p Programme, loc *time.Location) bool {
	if r.ChannelID != "" && p.ChannelID != r.ChannelID {
		return false
	}
	if loc == nil {
		loc = time.Local
	}
	local := p.Start.In(loc)
	if r.Weekdays != 0 && r.Weekdays&(1<<uint(local.Weekday())) == 0 {
		return false
	}
	if r.SlotMinute >= 0 {
		d := local.Hour()*60 + local.Minute() - r.SlotMinute
		if d < 0 {
			d = -d
		}
		if d > 12*60 {
			d = 24*60 - d
		}
		if d > 30 {
			return false
		}
	}
	switch r.Kind {
	case RuleSeries, "":
		if r.ShowGUID != "" && p.ShowGUID != "" {
			return r.ShowGUID == p.ShowGUID
		}
		return NormTitle(r.Title) != "" && NormTitle(p.Show()) == NormTitle(r.Title)
	case RuleMovie:
		title := NormTitle(r.Title)
		return title != "" && p.Episode == 0 && NormTitle(p.Title) == title
	case RuleKeyword:
		kw := NormTitle(r.Keyword)
		hay := NormTitle(p.Title + " " + p.EpisodeTitle + " " + p.Summary)
		return kw != "" && strings.Contains(" "+hay+" ", " "+kw+" ")
	}
	return false
}

// Eligible applies the rule's filters to the facts about an airing.
func (r Rule) Eligible(p Programme, loc *time.Location) bool {
	return r.Matches(p, loc) && (!r.NewOnly || p.Premiere)
}

// Plan is what one expansion changes.
type Plan struct {
	Insert []Job
	Update []Job
}

func (p Plan) Empty() bool { return len(p.Insert) == 0 && len(p.Update) == 0 }

// Expand matches rules against one user's guide and returns the jobs to
// create and the jobs to change. jobs are that user's stored jobs (rule
// jobs of any status, recent ones at least; pending one-offs); recorded is
// the set of episode keys the user already has. It is pure so it can be
// tested without a guide or a database.
//
//   - Each episode is scheduled once, at its earliest airing that has not
//     started (or the one in progress when no later airing is known).
//     RecordAgain allows a later airing after the previous job finishes.
//   - A pending job follows its airing when the guide moves it, by episode
//     key, or for poorly described airings by channel, title and time
//     within DriftWindow.
//   - A pending rule job whose airing left a guide that still covers that
//     time is skipped; a guide with no data for the slot changes nothing.
//   - One-offs follow drift but are never skipped by the guide.
func Expand(now time.Time, loc *time.Location, rules []Rule, guide []Programme, jobs []Job, recorded map[string]bool) Plan {
	return expand(now, loc, rules, guide, jobs, nil, func(key string) bool { return recorded[key] })
}

func expand(now time.Time, loc *time.Location, rules []Rule, guide []Programme, jobs []Job, leased map[string]bool, recorded func(string) bool) Plan {
	var plan Plan
	jobs = slices.Clone(jobs)
	rules = slices.Clone(rules)
	sort.SliceStable(rules, func(i, j int) bool {
		a, b := rules[i], rules[j]
		if a.Priority != b.Priority {
			return a.Priority > b.Priority
		}
		if a.Created.UnixMilli() != b.Created.UnixMilli() {
			return a.Created.Before(b.Created)
		}
		return a.ID < b.ID
	})
	horizon := now.Add(Horizon)
	byChannel := map[string][]Programme{}
	for _, p := range guide {
		if !p.End.After(p.Start) {
			continue
		}
		byChannel[p.ChannelID] = append(byChannel[p.ChannelID], p)
	}
	for _, list := range byChannel {
		sort.Slice(list, func(i, j int) bool { return list[i].Start.Before(list[j].Start) })
	}
	index := indexGuide(rules, guide, now, horizon)
	covered := func(channel string, start, end time.Time) bool {
		for _, p := range byChannel[channel] {
			if p.Start.Before(end) && p.End.After(start) {
				return true
			}
		}
		return false
	}
	byRule := map[string][]int{}
	for i, j := range jobs {
		if j.RuleID != "" {
			byRule[j.RuleID] = append(byRule[j.RuleID], i)
		}
	}
	changed := map[int]bool{}
	update := func(i int) { changed[i] = true }

	// Rules propose assignments in precedence order. Occupancy is decided
	// after all rules have released jobs that will move or be skipped.
	type assignment struct {
		at  int // -1 for a new job
		job Job
	}
	var assignments []assignment
	proposed := map[int]bool{}

	for _, rule := range rules {
		own := byRule[rule.ID]
		if !rule.Enabled {
			for _, i := range own {
				if !leased[jobs[i].ID] && jobs[i].Status.Pending() && jobs[i].Programme.Start.After(now) {
					jobs[i].Status, jobs[i].Reason = JobSkipped, ReasonRuleDisabled
					update(i)
				}
			}
			continue
		}
		chosen := map[string]Programme{}
		var keys []string
		for _, i := range index.candidates(rule) {
			p := guide[i]
			if !rule.Eligible(p, loc) {
				continue
			}
			key := EpisodeKey(p)
			prev, seen := chosen[key]
			switch {
			case !seen:
				keys = append(keys, key)
				chosen[key] = p
			case prev.Start.Before(now) && !p.Start.Before(now):
				// A full later airing beats one already in progress.
				chosen[key] = p
			case p.Start.Before(prev.Start) && (p.Start.Before(now) == prev.Start.Before(now)):
				chosen[key] = p
			}
		}
		sort.Strings(keys)
		byKey := map[string][]int{}
		for _, i := range own {
			j := &jobs[i]
			byKey[j.MatchKey] = append(byKey[j.MatchKey], i)
			if !leased[j.ID] && j.Status.Pending() && (j.PrePad != rule.PrePad || j.PostPad != rule.PostPad || j.Priority != rule.Priority) {
				j.PrePad, j.PostPad, j.Priority = rule.PrePad, rule.PostPad, rule.Priority
				update(i)
			}
		}
		claimed := map[int]bool{}
		alreadyRecorded := func(key string) bool {
			return !rule.RecordAgain && !isAiringKey(key) && recorded(key)
		}
		exact := map[string]int{}
		for _, key := range keys {
			p := chosen[key]
			for _, i := range byKey[key] {
				j := jobs[i]
				if j.Programme.Start.Equal(p.Start) && j.Programme.ChannelID == p.ChannelID {
					exact[key], claimed[i] = i, true
					break
				}
			}
		}
		for _, key := range keys {
			p := chosen[key]
			at, matched := exact[key]
			if !matched {
				at = -1
				for _, i := range byKey[key] {
					j := jobs[i]
					if claimed[i] {
						continue
					}
					// Earlier failed attempts and expired planner skips do
					// not claim a later repeat.
					if p.Start.After(j.Programme.Start) && (j.Status == JobFailed || j.Status == JobPartial ||
						rule.RecordAgain && j.Status == JobCompleted ||
						revivable(j) && !j.Programme.Start.After(now)) {
						continue
					}
					if p.Start.Equal(j.Programme.Start) {
						at = i // The store's rule/key/start must remain unique.
						break
					}
					if at < 0 || jobs[at].Status.Final() && !j.Status.Final() {
						at = i
					}
				}
				if at < 0 && isAiringKey(key) {
					at = driftMatch(jobs, own, claimed, p, now)
				}
			}
			if at >= 0 {
				claimed[at] = true
				j := jobs[at]
				if leased[j.ID] {
					continue
				}
				switch {
				case revivable(j) && j.Programme.Start.After(now):
					if alreadyRecorded(key) {
						continue
					}
					j.Status, j.Reason = JobScheduled, ""
					j.PrePad, j.PostPad, j.Priority = rule.PrePad, rule.PostPad, rule.Priority
				case j.Status.Pending():
				default:
					continue
				}
				follow(&j, key, p)
				proposed[at] = true
				assignments = append(assignments, assignment{at, j})
				continue
			}
			if !alreadyRecorded(key) {
				assignments = append(assignments, assignment{-1, Job{UserID: rule.UserID, RuleID: rule.ID, MatchKey: key, Programme: p, PrePad: rule.PrePad, PostPad: rule.PostPad, Priority: rule.Priority, Status: JobScheduled}})
			}
		}
		for _, i := range own {
			j := &jobs[i]
			if claimed[i] || leased[j.ID] || !j.Status.Pending() || !j.Programme.Start.After(now) || j.Programme.Start.After(horizon) {
				continue
			}
			airing := j.Programme
			if current, ok := nearbyAiring(byChannel[airing.ChannelID], *j, false); ok {
				airing = current
			}
			switch {
			case !rule.Eligible(airing, loc):
				j.Status, j.Reason = JobSkipped, ReasonRuleChanged
				update(i)
			case covered(j.Programme.ChannelID, j.Programme.Start, j.Programme.End):
				j.Status, j.Reason = JobSkipped, ReasonNotInGuide
				update(i)
			}
		}
	}

	activeAirings := map[string]int{}
	for i, j := range jobs {
		if !proposed[i] && (j.Status.Pending() || j.Status == JobRecording) {
			activeAirings[AiringKey(j.Programme)]++
		}
	}
	for i := range jobs {
		j := &jobs[i]
		if j.RuleID != "" || leased[j.ID] || !j.Status.Pending() || !j.Programme.Start.After(now) {
			continue
		}
		p, ok := nearbyAiring(byChannel[j.Programme.ChannelID], *j, true)
		if !ok {
			continue
		}
		from, to := AiringKey(j.Programme), AiringKey(p)
		if from != to && activeAirings[to] != 0 {
			continue
		}
		key := j.MatchKey
		if isAiringKey(key) {
			key = to
		}
		if follow(j, key, p) {
			activeAirings[from]--
			activeAirings[to]++
			update(i)
		}
	}

	for _, candidate := range assignments {
		i, j := candidate.at, candidate.job
		airing := AiringKey(j.Programme)
		if activeAirings[airing] != 0 {
			if i >= 0 && jobs[i].Status.Pending() {
				jobs[i].Status, jobs[i].Reason = JobSkipped, ReasonRuleChanged
				update(i)
			}
			continue
		}
		activeAirings[airing]++
		if i < 0 {
			plan.Insert = append(plan.Insert, j)
		} else if jobs[i].Status != j.Status || follow(&jobs[i], j.MatchKey, j.Programme) {
			jobs[i] = j
			update(i)
		}
	}

	idx := make([]int, 0, len(changed))
	for i := range changed {
		idx = append(idx, i)
	}
	sort.Ints(idx)
	for _, i := range idx {
		plan.Update = append(plan.Update, jobs[i])
	}
	return plan
}

// follow moves a pending job onto p. It reports whether anything changed.
func follow(j *Job, key string, p Programme) bool {
	same := j.MatchKey == key && j.Programme.ChannelID == p.ChannelID && j.Programme.Start.Equal(p.Start) && j.Programme.End.Equal(p.End) && j.Programme.Title == p.Title && j.Programme.EpisodeTitle == p.EpisodeTitle &&
		j.Programme.Rating == p.Rating && j.Programme.ShowGUID == p.ShowGUID && j.Programme.Premiere == p.Premiere
	if same {
		return false
	}
	j.MatchKey, j.Programme = key, p
	return true
}

// driftMatch finds a pending job for a poorly described airing that the
// guide moved: same channel and title, start within DriftWindow.
func driftMatch(jobs []Job, own []int, claimed map[int]bool, p Programme, now time.Time) int {
	at, best := -1, DriftWindow+1
	for _, i := range own {
		j := jobs[i]
		if claimed[i] || !isAiringKey(j.MatchKey) || j.Programme.ChannelID != p.ChannelID || NormTitle(j.Programme.Show()) != NormTitle(p.Show()) {
			continue
		}
		if !j.Status.Pending() && !(revivable(j) && j.Programme.Start.After(now)) {
			continue
		}
		if d := absDuration(j.Programme.Start.Sub(p.Start)); d <= DriftWindow && d < best {
			at, best = i, d
		}
	}
	return at
}

// nearbyAiring finds the current facts for an airing on the same channel.
// One-offs can also follow a title to a nearby slot when the episode
// key has changed.
func nearbyAiring(list []Programme, j Job, allowTitleDrift bool) (Programme, bool) {
	var out Programme
	best := DriftWindow + 1
	start := j.Programme.Start.Add(-DriftWindow)
	first := sort.Search(len(list), func(i int) bool { return !list[i].Start.Before(start) })
	title := NormTitle(j.Programme.Show())
	airingKey := isAiringKey(j.MatchKey)
	for _, p := range list[first:] {
		d := absDuration(p.Start.Sub(j.Programme.Start))
		if d > DriftWindow {
			break
		}
		sameEpisode := !airingKey && EpisodeKey(p) == j.MatchKey
		sameTitle := (d == 0 || airingKey || allowTitleDrift) && NormTitle(p.Show()) == title
		if (sameEpisode || sameTitle) && d < best {
			out, best = p, d
		}
	}
	return out, best <= DriftWindow
}

func absDuration(d time.Duration) time.Duration {
	if d < 0 {
		return -d
	}
	return d
}

// Unrestricted rules share one index of the bounded guide window. Keywords
// index their first word and still verify the full phrase in Matches.
type guideIndex struct {
	channels, series, titles, guids, keywords map[string][]int
}

func indexGuide(rules []Rule, guide []Programme, now, horizon time.Time) guideIndex {
	index := guideIndex{map[string][]int{}, map[string][]int{}, map[string][]int{}, map[string][]int{}, map[string][]int{}}
	words := map[string]bool{}
	for _, rule := range rules {
		if rule.Enabled && rule.ChannelID == "" && rule.Kind == RuleKeyword {
			word, _, _ := strings.Cut(NormTitle(rule.Keyword), " ")
			words[word] = true
		}
	}
	for i, p := range guide {
		if !p.End.After(p.Start) || !p.End.After(now) || !p.Start.Before(horizon) {
			continue
		}
		index.channels[p.ChannelID] = append(index.channels[p.ChannelID], i)
		title, show := NormTitle(p.Title), NormTitle(p.Show())
		index.titles[title] = append(index.titles[title], i)
		index.series[show] = append(index.series[show], i)
		if p.ShowGUID != "" {
			index.guids[p.ShowGUID] = append(index.guids[p.ShowGUID], i)
		}
		if len(words) != 0 {
			for word := range strings.FieldsSeq(NormTitle(p.Title + " " + p.EpisodeTitle + " " + p.Summary)) {
				matches := index.keywords[word]
				if words[word] && (len(matches) == 0 || matches[len(matches)-1] != i) {
					index.keywords[word] = append(matches, i)
				}
			}
		}
	}
	return index
}

func (i guideIndex) candidates(rule Rule) []int {
	if rule.ChannelID != "" {
		return i.channels[rule.ChannelID]
	}
	switch rule.Kind {
	case RuleKeyword:
		word, _, _ := strings.Cut(NormTitle(rule.Keyword), " ")
		return i.keywords[word]
	case RuleMovie:
		return i.titles[NormTitle(rule.Title)]
	default:
		title := i.series[NormTitle(rule.Title)]
		if rule.ShowGUID == "" {
			return title
		}
		out := append([]int(nil), title...)
		return append(out, i.guids[rule.ShowGUID]...)
	}
}
