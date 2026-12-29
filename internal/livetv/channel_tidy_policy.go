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

func init() {
	store.Register("livetv_cleanup", 1, `CREATE TABLE livetv_cleanup_rules(id INTEGER PRIMARY KEY,data TEXT NOT NULL);`)
}

// One selection shares its exclusions across newly enabled groups. Store
// the two lists once, never their Cartesian product.
type tidyExceptions struct {
	Groups []tidyGroup `json:"groups"`
	IDs    []string    `json:"ids"`
}
type tidyPolicy struct {
	Exceptions []tidyExceptions `json:"exceptions,omitempty"`
	Clean      tidyScope        `json:"clean"`
	Keep       map[string]bool  `json:"keep,omitempty"`
}
type tidyRequest struct {
	Action          string      `json:"action"`
	Restore         bool        `json:"restore,omitempty"`
	All             bool        `json:"all,omitempty"`
	Groups          []tidyGroup `json:"groups,omitempty"`
	ChannelIDs      []string    `json:"channelIds,omitempty"`
	PreviousExclude *[]string   `json:"previousExclude,omitempty"`
	Exclude         []string    `json:"exclude,omitempty"`
	Offset          int         `json:"offset,omitempty"`
	Limit           int         `json:"limit,omitempty"`
	Revision        string      `json:"revision,omitempty"`
}

func (r *tidyRequest) validate() error {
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
				x.IDs = slices.DeleteFunc(x.IDs, func(id string) bool { return ids[id] })
			}
			p.Exceptions = slices.DeleteFunc(p.Exceptions, func(x tidyExceptions) bool { return len(x.IDs) == 0 })
		}
		return
	}
	scope := &p.Clean
	if r.All {
		p.Exceptions = nil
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
	if r.Restore {
		for i := range p.Exceptions {
			x := &p.Exceptions[i]
			x.Groups = slices.DeleteFunc(x.Groups, func(g tidyGroup) bool { return chosen[g] })
		}
		p.Exceptions = slices.DeleteFunc(p.Exceptions, func(x tidyExceptions) bool { return len(x.Groups) == 0 })
	} else if len(r.Exclude) > 0 {
		existing := map[tidyGroup]bool{}
		for _, g := range *list {
			existing[g] = true
		}
		var added []tidyGroup
		for _, g := range r.Groups {
			if !existing[g] {
				added = append(added, g)
				existing[g] = true
			}
		}
		if len(added) > 0 {
			p.Exceptions = append(p.Exceptions, tidyExceptions{Groups: added, IDs: r.Exclude})
		}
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
	providerSkip map[tidyGroup]map[string]bool
	ownerSkip    map[*compiledOwnerGroup]map[string]bool
	skipped      map[string]bool
	all          bool
	providers    map[tidyGroup]bool
	owners       []*compiledOwnerGroup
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
func (m *tidyMatcher) exceptions(batches []tidyExceptions, owners map[string]*compiledOwnerGroup) {
	if len(batches) == 0 {
		return
	}
	m.providerSkip = map[tidyGroup]map[string]bool{}
	m.ownerSkip = map[*compiledOwnerGroup]map[string]bool{}
	m.skipped = map[string]bool{}
	for _, batch := range batches {
		skip := make(map[string]bool, len(batch.IDs))
		for _, id := range batch.IDs {
			skip[id] = true
			m.skipped[id] = true
		}
		for _, g := range batch.Groups {
			if g.OwnerGroupID != "" {
				m.ownerSkip[owners[g.OwnerGroupID]] = skip
			} else {
				m.providerSkip[g] = skip
			}
		}
	}
}
func (m tidyMatcher) matches(t channelRuleTarget) bool {
	key := tidyGroup{SourceID: t.SourceID, Group: t.Group}
	if m.providers[key] && !m.providerSkip[key][t.ID] {
		return !m.all
	}
	for _, g := range m.owners {
		if !m.ownerSkip[g][t.ID] && g.matchesTarget(t) {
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
