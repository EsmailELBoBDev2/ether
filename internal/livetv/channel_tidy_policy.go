package livetv

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/braedonsaunders/ether/internal/store"
)

// A provider group belongs to a particular source. Owner group names and
// provider group names can coincide, so neither is looked up by display text.
type tidyGroup struct {
	OwnerGroupID string `json:"ownerGroupId,omitempty"`
	SourceID     string `json:"sourceId,omitempty"`
	Group        string `json:"group,omitempty"`
}
type tidyScope struct {
	All    bool        `json:"all,omitempty"`
	Groups []tidyGroup `json:"groups,omitempty"`
	Except []tidyGroup `json:"except,omitempty"`
}

func init() {
	store.Register("livetv_cleanup", 1, `CREATE TABLE livetv_cleanup_rules(id INTEGER PRIMARY KEY,data TEXT NOT NULL);`)
}

// Exclusions follow the selected rules, even when a station joins later.
// Preserve only memberships that already covered the row at review time.
type tidyExceptions struct {
	Prior  map[string][]tidyGroup `json:"prior,omitempty"`
	Groups []tidyGroup            `json:"groups"`
	IDs    []string               `json:"ids"`
}
type tidyPolicy struct {
	// A checked group can override an individual Restore only within
	// that group. Removing the group exposes the individual choice again.
	Allow      map[string][]tidyGroup `json:"allow,omitempty"`
	Exceptions []tidyExceptions       `json:"exceptions,omitempty"`
	Clean      tidyScope              `json:"clean"`
	Keep       map[string]bool        `json:"keep,omitempty"`
}
type tidyRequest struct {
	Action          string      `json:"action"`
	Restore         bool        `json:"restore,omitempty"`
	All             bool        `json:"all,omitempty"`
	Groups          []tidyGroup `json:"groups,omitempty"`
	ChannelIDs      []string    `json:"channelIds,omitempty"`
	Include         []string    `json:"include,omitempty"`
	PreviousInclude []string    `json:"previousInclude,omitempty"`
	RevisedOffset   int         `json:"revisedOffset,omitempty"`
	PreviousExclude *[]string   `json:"previousExclude,omitempty"`
	Exclude         []string    `json:"exclude,omitempty"`
	Offset          int         `json:"offset,omitempty"`
	Limit           int         `json:"limit,omitempty"`
	Revision        string      `json:"revision,omitempty"`
}

func (r *tidyRequest) validate() error {
	if r.RevisedOffset < 0 || (r.PreviousExclude == nil && (r.RevisedOffset != 0 || len(r.PreviousInclude) > 0)) || len(r.Include) > 200000 || len(r.PreviousInclude) > 200000 {
		return ErrChannelChanged
	}
	if r.PreviousExclude != nil && (r.Revision == "" || len(*r.PreviousExclude) > 200000) {
		return ErrChannelChanged
	}
	if r.Action != "clean" {
		return errors.New("choose a channel action")
	}
	if r.Offset < 0 || r.Limit < 0 || r.Limit > channelPageMax {
		return errors.New("invalid channel page")
	}
	choices := 0
	for _, on := range []bool{r.All, len(r.Groups) > 0, len(r.ChannelIDs) > 0} {
		if on {
			choices++
		}
	}
	if choices != 1 || len(r.Groups) > 20000 || len(r.ChannelIDs) > 200000 || len(r.Exclude) > 200000 {
		return errors.New("choose groups or channels")
	}
	for _, g := range r.Groups {
		if (g.OwnerGroupID == "") == (g.SourceID == "") || g.OwnerGroupID != "" && g.Group != "" || len(g.Group) > 4096 || len(g.SourceID) > 1024 || len(g.OwnerGroupID) > 1024 {
			return errors.New("invalid channel group")
		}
	}
	for _, ids := range [][]string{r.ChannelIDs, r.Exclude} {
		for _, id := range ids {
			if strings.TrimSpace(id) == "" {
				return errors.New("channel id is required")
			}
		}
	}
	return nil
}

func readTidyPolicy(ctx context.Context, q store.Querier) (p tidyPolicy, err error) {
	var raw []byte
	err = q.QueryRowContext(ctx, "SELECT data FROM livetv_cleanup_rules WHERE id=1").Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return p, nil
	}
	if err == nil {
		err = json.Unmarshal(raw, &p)
	}
	return p, err
}
func (p *tidyPolicy) change(r tidyRequest) {
	if len(r.ChannelIDs) != 0 {
		if !r.Restore {
			ids := map[string]bool{}
			for _, id := range r.ChannelIDs {
				ids[id] = true
			}
			for i := range p.Exceptions {
				x := &p.Exceptions[i]
				x.IDs = slices.DeleteFunc(x.IDs, func(id string) bool {
					if ids[id] {
						delete(x.Prior, id)
						return true
					}
					return false
				})
			}
			p.Exceptions = slices.DeleteFunc(p.Exceptions, func(x tidyExceptions) bool { return len(x.IDs) == 0 })
		}
		return
	}
	scope := &p.Clean
	if r.All {
		p.Exceptions = nil
		p.Allow = nil
		*scope = tidyScope{All: !r.Restore}
		return
	}
	// When All is on, only the exceptions have to be saved.
	list := &scope.Groups
	if scope.All {
		list = &scope.Except
	}
	chosen := make(map[tidyGroup]bool, len(r.Groups))
	for _, g := range r.Groups {
		chosen[g] = true
	}
	if !r.Restore && len(p.Exceptions) > 0 {
		// A new overlapping rule must respect a saved exception. Extend
		// the scopes, without duplicating the channel IDs for every new rule.
		active := make(map[tidyGroup]bool, len(scope.Groups))
		for _, g := range scope.Groups {
			active[g] = true
		}
		var added []tidyGroup
		for _, g := range r.Groups {
			if !active[g] {
				added = append(added, g)
				active[g] = true
			}
		}
		if len(added) > 0 {
			for i := range p.Exceptions {
				x := &p.Exceptions[i]
				x.Groups = append(slices.Clip(x.Groups), added...)
			}
		}
	}
	if r.Restore {
		for id, allowed := range p.Allow {
			remain := slices.DeleteFunc(allowed, func(g tidyGroup) bool { return chosen[g] })
			if len(remain) == 0 {
				delete(p.Allow, id)
			} else {
				p.Allow[id] = remain
			}
		}
		for i := range p.Exceptions {
			x := &p.Exceptions[i]
			x.Groups = slices.DeleteFunc(x.Groups, func(g tidyGroup) bool { return chosen[g] })
			for id, groups := range x.Prior {
				remain := slices.DeleteFunc(groups, func(g tidyGroup) bool { return chosen[g] })
				if len(remain) == 0 {
					delete(x.Prior, id)
				} else {
					x.Prior[id] = remain
				}
			}
		}
		p.Exceptions = slices.DeleteFunc(p.Exceptions, func(x tidyExceptions) bool { return len(x.Groups) == 0 })
	}
	*list = slices.DeleteFunc(slices.Clone(*list), func(g tidyGroup) bool { return chosen[g] })
	if scope.All == r.Restore {
		for _, g := range r.Groups {
			if chosen[g] {
				*list = append(*list, g)
				delete(chosen, g)
			}
		}
	}
}

type tidyMatcher struct {
	keep      map[string]bool
	allow     map[string][]tidyGroup
	ownerKeys map[*compiledOwnerGroup]tidyGroup
	skipped   map[string][]tidySkip
	all       bool
	providers map[tidyGroup]bool
	owners    []*compiledOwnerGroup
}

func compileTidyScope(scope tidyScope, owners map[string]*compiledOwnerGroup) tidyMatcher {
	m := tidyMatcher{all: scope.All}
	groups := scope.Groups
	if scope.All {
		groups = scope.Except
	}
	for _, g := range groups {
		if g.OwnerGroupID != "" {
			if owner := owners[g.OwnerGroupID]; owner != nil {
				m.owners = append(m.owners, owner)
				if m.ownerKeys == nil {
					m.ownerKeys = map[*compiledOwnerGroup]tidyGroup{}
				}
				m.ownerKeys[owner] = g
			}
		} else {
			if m.providers == nil {
				m.providers = make(map[tidyGroup]bool)
			}
			m.providers[g] = true
		}
	}
	return m
}

type tidySkip struct {
	groups map[tidyGroup]bool
	prior  []tidyGroup
}

func (m *tidyMatcher) exceptions(batches []tidyExceptions) {
	if len(batches) == 0 {
		return
	}
	m.skipped = map[string][]tidySkip{}
	for _, batch := range batches {
		groups := make(map[tidyGroup]bool, len(batch.Groups))
		for _, g := range batch.Groups {
			groups[g] = true
		}
		for _, id := range batch.IDs {
			m.skipped[id] = append(m.skipped[id], tidySkip{groups, batch.Prior[id]})
		}
	}
}
func (m tidyMatcher) excluded(id string, key tidyGroup) bool {
	if m.keep[id] && !slices.Contains(m.allow[id], key) {
		return true
	}
	for _, x := range m.skipped[id] {
		if x.groups[key] && !slices.Contains(x.prior, key) {
			return true
		}
	}
	return false
}
func (m tidyMatcher) memberships(t channelRuleTarget) []tidyGroup {
	var out []tidyGroup
	key := tidyGroup{SourceID: t.SourceID, Group: t.Group}
	if m.providers[key] && !m.excluded(t.ID, key) {
		out = append(out, key)
	}
	for _, g := range m.owners {
		k := m.ownerKeys[g]
		if g.matchesTarget(t) && !m.excluded(t.ID, k) {
			out = append(out, k)
		}
	}
	return out
}

// Distinguish a dormant exception from an excluded current member.
func (m tidyMatcher) decision(t channelRuleTarget) (selected, covered bool) {
	key := tidyGroup{SourceID: t.SourceID, Group: t.Group}
	if m.providers[key] {
		covered = true
		if !m.excluded(t.ID, key) {
			return !m.all, !m.all
		}
	}
	for _, g := range m.owners {
		if g.matchesTarget(t) {
			covered = true
			if !m.excluded(t.ID, m.ownerKeys[g]) {
				return !m.all, !m.all
			}
		}
	}
	return m.all, m.all || covered
}
func (m tidyMatcher) matches(t channelRuleTarget) bool {
	selected, _ := m.decision(t)
	return selected
}

func (s *Service) tidyOwners(ctx context.Context, scopes ...tidyScope) (map[string]*compiledOwnerGroup, error) {
	wanted := map[string]bool{}
	for _, scope := range scopes {
		for _, list := range [][]tidyGroup{scope.Groups, scope.Except} {
			for _, g := range list {
				if g.OwnerGroupID != "" {
					wanted[g.OwnerGroupID] = true
				}
			}
		}
	}
	if len(wanted) == 0 {
		return nil, nil
	}
	groups, err := s.OwnerGroups(ctx)
	if err != nil {
		return nil, err
	}
	names, err := s.sourceNamesMap(ctx)
	if err != nil {
		return nil, err
	}
	out := map[string]*compiledOwnerGroup{}
	for _, g := range groups {
		if wanted[g.ID] {
			out[g.ID], err = compileSingleOwnerGroup(g, names)
			if err != nil {
				return nil, fmt.Errorf("channel group: %w", err)
			}
		}
	}
	return out, nil
}

// Rechecking a saved exception opts that station back into the selected
// rules. Keep exceptions belonging to unrelated groups intact. Both
// projections share the original policy, so never edit its slices in place.
func (p tidyPolicy) including(ids []string, groups []tidyGroup, list []ChannelSummary, match tidyMatcher) (tidyPolicy, error) {
	if len(ids) == 0 {
		return p, nil
	}
	wanted := make(map[string]bool, len(ids))
	for _, id := range ids {
		wanted[id] = true
	}
	p.Allow = maps.Clone(p.Allow)
	for i := range list {
		c := &list[i]
		if wanted[c.ID] && c.Kind == "iptv" && c.SourceID != "" && c.MergedInto == "" && match.matches(targetFromSummary(*c)) {
			wanted[c.ID] = false
			if p.Keep[c.ID] {
				if p.Allow == nil {
					p.Allow = map[string][]tidyGroup{}
				}
				allowed := slices.Clone(p.Allow[c.ID])
				for _, g := range match.memberships(targetFromSummary(*c)) {
					if !slices.Contains(allowed, g) {
						allowed = append(allowed, g)
					}
				}
				p.Allow[c.ID] = allowed
			}
		}
	}
	for _, missing := range wanted {
		if missing {
			return p, ErrChannelChanged
		}
	}
	chosen := make(map[tidyGroup]bool, len(groups))
	for _, g := range groups {
		chosen[g] = true
	}
	batches := p.Exceptions
	p.Exceptions = nil
	for _, x := range batches {
		var affected, other []string
		for _, id := range x.IDs {
			if _, ok := wanted[id]; ok {
				affected = append(affected, id)
			} else {
				other = append(other, id)
			}
		}
		if len(affected) == 0 {
			p.Exceptions = append(p.Exceptions, x)
			continue
		}
		add := func(ids []string, scope []tidyGroup) {
			if len(ids) == 0 || len(scope) == 0 {
				return
			}
			part := tidyExceptions{IDs: ids, Groups: scope, Prior: map[string][]tidyGroup{}}
			for _, id := range ids {
				if prior := x.Prior[id]; len(prior) > 0 {
					part.Prior[id] = prior
				}
			}
			p.Exceptions = append(p.Exceptions, part)
		}
		add(other, x.Groups)
		add(affected, slices.DeleteFunc(slices.Clone(x.Groups), func(g tidyGroup) bool { return chosen[g] }))
	}
	return p, nil
}
