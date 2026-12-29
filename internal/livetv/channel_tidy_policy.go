package livetv

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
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

type tidyPolicy struct {
	MembershipChange string      `json:"membershipChange,omitempty"`
	Pending          *tidyIntent `json:"-"`
	Clean            tidyScope   `json:"clean"`
	Notice           string      `json:"notice,omitempty"`
	Busy             bool        `json:"busy,omitempty"`
}
type tidyRequest struct {
	membershipChange string
	Action           string      `json:"action"`
	Restore          bool        `json:"restore,omitempty"`
	All              bool        `json:"all,omitempty"`
	Groups           []tidyGroup `json:"groups,omitempty"`
	ChannelIDs       []string    `json:"channelIds,omitempty"`
	Exclude          []string    `json:"exclude,omitempty"`
	Offset           int         `json:"offset,omitempty"`
	Limit            int         `json:"limit,omitempty"`
	Revision         string      `json:"revision,omitempty"`
}

func (r *tidyRequest) validate() error {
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
	var raw, job []byte
	var phase, holder string
	err = q.QueryRowContext(ctx, `SELECT COALESCE((SELECT data FROM livetv_cleanup_rules WHERE id=1), '{}'),COALESCE(j.data,''),COALESCE(j.phase,''),COALESCE(j.holder,'') FROM (SELECT 1 AS id) x LEFT JOIN livetv_cleanup_job j ON j.id=x.id`).Scan(&raw, &job, &phase, &holder)
	if err == nil {
		err = json.Unmarshal(raw, &p)
	}
	if err == nil && phase != "" {
		p.Pending = &tidyIntent{}
		err = json.Unmarshal(job, p.Pending)
		p.Pending.Phase, p.Pending.Holder = phase, holder
		p.Pending.Request.membershipChange = p.Pending.MembershipChange
		p.Busy = true
	}
	return p, err
}

func (p *tidyPolicy) change(r tidyRequest) {
	if len(r.ChannelIDs) != 0 {
		return
	}
	scope := &p.Clean
	if r.All {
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
func (m tidyMatcher) matches(t channelRuleTarget) bool {
	if m.providers[tidyGroup{SourceID: t.SourceID, Group: t.Group}] {
		return !m.all
	}
	for _, g := range m.owners {
		if g.matchesTarget(t) {
			return !m.all
		}
	}
	return m.all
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

// A group edit can remove the last way to reach a heading in the console.
// Attach the request to the existing write. No rules means no extra statement.
// A later edit gets its own revision, so completing an older job cannot clear it.
func saveGroupsAndScheduleCleanup(ctx context.Context, tx *sql.Tx, raw []byte) error {
	var rules string
	if err := tx.QueryRowContext(ctx, `INSERT INTO livetv_owner_groups(id,data) VALUES(1,?) ON CONFLICT(id) DO UPDATE SET data=excluded.data
 RETURNING COALESCE((SELECT data FROM livetv_cleanup_rules WHERE id=1),'')`, raw).Scan(&rules); err != nil {
		return err
	}
	if rules == "" {
		return nil
	}
	var policy tidyPolicy
	if err := json.Unmarshal([]byte(rules), &policy); err != nil {
		return err
	}
	if len(policy.ownerRules()) == 0 {
		return nil
	}
	policy.MembershipChange = randomID()
	data, err := json.Marshal(policy)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "UPDATE livetv_cleanup_rules SET data=? WHERE id=1", string(data))
	return err
}
func (p tidyPolicy) ownerRules() []tidyGroup {
	var out []tidyGroup
	for _, g := range p.Clean.Groups {
		if g.OwnerGroupID != "" {
			out = append(out, g)
		}
	}
	return out
}
