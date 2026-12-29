package livetv

import (
	"context"
	"hash/maphash"
	"time"
	"unicode/utf8"
)

type tidyPlan struct {
	clean tidyMatcher
	index *channelLogoIndex
	now   time.Time

	keep map[string]bool
}

func (s *Service) compileTidy(ctx context.Context, p tidyPolicy, idx *channelLogoIndex, now time.Time) (*tidyPlan, error) {
	owners, err := s.tidyOwners(ctx, p.Clean)
	if err != nil {
		return nil, err
	}
	return &tidyPlan{clean: compileTidyScope(p.Clean, owners), index: idx, now: now, keep: p.Keep}, nil
}

func tidyEligible(c Channel) bool { return c.Kind == "iptv" && c.SourceID != "" && c.MergedInto == "" }

// Legacy owner edits predating ProviderName can be identified by the raw
// playlist label fingerprint. Do not reinterpret them as provider labels.
func ownerNamed(c Channel) bool {
	if c.ProviderName != "" {
		return !automaticName(c.Tidy)
	}
	id := c.PlaylistIdentity
	return id != nil && id.Label != "" && id.Label != stableID(id.Family, c.Name, c.TvgName, normGroup(c.Group))
}

func labelGroupKey(c Channel) tidyGroup { return tidyGroup{SourceID: c.SourceID, Group: c.Group} }

// Only the rule is durable. These labels belong to the same generation
// as the console sort orders. Never mutate the underlying channel cache.
type tidyLookup struct {
	generation int64
	byID       map[string]*ChannelTidy
	groups     map[tidyGroup]*groupEvidence
	artwork    string
	rebuilt    int
	buildTime  time.Duration
}

type groupEvidence struct {
	labelGroup
	stamp uint64
}

var labelSeed = maphash.MakeSeed()

// Fold the fields that actually affect a label. Reordering SQL rows or
// updating health and favourites must not change a group's evidence.
func labelStamp(c ChannelSummary, selected, kept bool) uint64 {
	return maphash.Comparable(labelSeed, struct {
		ID, Name, Logo, Guide, GuideSource string
		Selected, Kept, Owner, Custom      bool
	}{c.ID, c.Name, c.Logo, c.GuideID, c.GuideSourceID, selected, kept, c.ownerLabel, c.customLogo})
}

func (l *tidyLookup) show(c Channel) Channel {
	if l == nil {
		return c
	}
	return withLabel(c, l.byID[c.ID])
}
func withLabel(c Channel, label *ChannelTidy) Channel {
	c = rawChannel(c)
	c.Tidy = label
	if t := c.Tidy; t != nil {
		if t.CleanName {
			c.ProviderName, c.Name = c.Name, c.displayName()
		}
		if t.CleanLogo {
			c.Logo, c.LogoMatched = t.DisplayLogo, true
		}
	}
	return c
}
func (s *Service) currentLabels(ctx context.Context) (*tidyLookup, error) {
	if !s.tidyActive.Load() {
		return nil, nil
	}
	if _, err := s.channelSummaries(ctx); err != nil {
		return nil, err
	}
	return s.tidyIndex.Load(), nil
}
func rawSummary(c ChannelSummary) ChannelSummary {
	if t := c.Tidy; t != nil {
		if t.CleanName {
			c.Name, c.ProviderName = c.ProviderName, ""
		}
		if t.CleanLogo {
			c.Logo = ""
		}
		c.Tidy = nil
	}
	return c
}

// Every surface including preview uses this decision. Membership and
// collision checks take raw input. Hand edits reserve their own spelling.
func (p *tidyPlan) presentation(c ChannelSummary, l channelLabel, g *labelGroup, guide string) *ChannelTidy {
	if p.keep[c.ID] {
		return &ChannelTidy{KeepOriginal: true}
	}
	if !p.clean.matches(targetFromSummary(c)) {
		return nil
	}
	var t ChannelTidy
	if !c.ownerLabel {
		t.Heading = l.Heading
		if !l.Empty && !l.Heading && l.EventTitle == "" && l.Clean != "" {
			if name := g.clean(l, c.Name); name != "" && name != c.Name && utf8.RuneCountInString(name) <= 200 {
				t.CleanName, t.DisplayName = true, name
			}
		}
	}
	if c.Logo == "" && !c.customLogo && !l.Heading && !l.Empty && !l.Radio && !l.Continuous && l.EventTitle == "" {
		name := c.Name
		if t.CleanName {
			name = t.DisplayName
		}
		logo := p.index.exact(name)
		if guide != "" {
			if logo == "" || logo == guide {
				logo = guide
			} else {
				logo = ""
			}
		}
		if logo != "" && validHTTP(logo) {
			t.DisplayLogo, t.CleanLogo = logo, true
		}
	}
	if t == (ChannelTidy{}) {
		return nil
	}
	return &t
}

func (s *Service) projectLabels(ctx context.Context, list []ChannelSummary, policy tidyPolicy, idx *channelLogoIndex) (*tidyLookup, error) {
	started := time.Now()
	p, err := s.compileTidy(ctx, policy, idx, s.o.Now())
	if err != nil {
		return nil, err
	}
	lookup := &tidyLookup{byID: make(map[string]*ChannelTidy, len(list)), groups: map[tidyGroup]*groupEvidence{}}
	if idx != nil {
		lookup.artwork = idx.revision
	}
	previous := s.tidyIndex.Load()
	groups := map[tidyGroup][]int{}
	for i := range list {
		c := &list[i]
		if c.SourceID == "" || c.Kind != "iptv" || c.MergedInto != "" {
			continue
		}
		key := tidyGroup{SourceID: c.SourceID, Group: c.Group}
		groups[key] = append(groups[key], i)
	}
	for key, positions := range groups {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		e := &groupEvidence{}
		active := false
		for _, i := range positions {
			c := rawSummary(list[i])
			selected := p.clean.matches(targetFromSummary(c))
			active = active || selected
			e.stamp += labelStamp(c, selected, p.keep[c.ID])
			if p.keep[c.ID] {
				lookup.byID[c.ID] = &ChannelTidy{KeepOriginal: true}
			}
		}
		if !active {
			continue
		}
		if previous != nil && previous.artwork == lookup.artwork {
			if old := previous.groups[key]; old != nil && old.stamp == e.stamp {
				lookup.groups[key] = old
				for _, i := range positions {
					id := list[i].ID
					if t := previous.byID[id]; t != nil {
						lookup.byID[id] = t
					}
				}
				continue
			}
		}
		lookup.groups[key] = e
		lookup.rebuilt++
		g := &e.labelGroup
		for _, i := range positions {
			c := rawSummary(list[i])
			if p.clean.matches(targetFromSummary(c)) {
				g.observe(c.Name)
			}
		}
		labels := make([]channelLabel, len(positions))
		for j, i := range positions {
			c := rawSummary(list[i])
			labels[j] = readChannelLabel(c.Name, p.now, nil)
			if c.ownerLabel || p.keep[c.ID] || !p.clean.matches(targetFromSummary(c)) {
				g.count(c.Name)
			} else {
				g.count(g.proposed(labels[j]))
			}
		}
		for start := 0; start < len(positions); start += 200 {
			part := positions[start:min(start+200, len(positions))]
			var guide []Channel
			for _, i := range part {
				c := rawSummary(list[i])
				if c.GuideID != "" && c.Logo == "" && !c.customLogo {
					guide = append(guide, Channel{ID: c.ID, SourceID: c.SourceID, GuideID: c.GuideID, GuideSourceID: c.GuideSourceID})
				}
			}
			var logos map[string]string
			if len(guide) > 0 {
				logos = s.GuideChannelLogos(ctx, guide)
			}
			for j, i := range part {
				c := rawSummary(list[i])
				if t := p.presentation(c, labels[start+j], g, logos[c.ID]); t != nil {
					lookup.byID[c.ID] = t
				}
			}
		}
	}
	lookup.buildTime = time.Since(started)
	return lookup, nil
}

// A page or a single channel always uses its fresh row and matching rules.
// After an edit only the sibling counts may be one generation behind. The
// next snapshot refreshes those counts without delaying a tune.
func (s *Service) presentLabels(ctx context.Context, cs map[string]Channel) error {
	if !s.tidyActive.Load() || len(cs) == 0 {
		return nil
	}
	old := s.tidyIndex.Load()
	if old == nil {
		var err error
		old, err = s.currentLabels(ctx)
		if err != nil || old == nil {
			return err
		}
	}
	generation, err := tidyGeneration(ctx, s.o.DB)
	if err != nil {
		return err
	}
	if old.generation == generation {
		for id, c := range cs {
			cs[id] = old.show(c)
		}
		return nil
	}
	policy, err := readTidyPolicy(ctx, s.o.DB)
	if err != nil || len(policy.Clean.Groups) == 0 {
		return err
	}
	plan, err := s.compileTidy(ctx, policy, s.tidyArt.Load(), s.o.Now())
	if err != nil {
		return err
	}
	var guide []Channel
	for _, c := range cs {
		if tidyEligible(c) && c.GuideID != "" && c.Logo == "" && !c.CustomLogo {
			guide = append(guide, c)
		}
	}
	logos := s.GuideChannelLogos(ctx, guide)
	for id, c := range cs {
		if !tidyEligible(c) {
			continue
		}
		summary := ChannelSummary{ID: c.ID, Name: c.Name, Number: c.Number, Group: c.Group, SourceID: c.SourceID, GuideID: c.GuideID, GuideSourceID: c.GuideSourceID, Logo: c.Logo, customLogo: c.CustomLogo, ownerLabel: ownerNamed(c)}
		var group *labelGroup
		if e := old.groups[labelGroupKey(c)]; e != nil {
			group = &e.labelGroup
		}
		t := plan.presentation(summary, readChannelLabel(c.Name, plan.now, nil), group, logos[id])
		cs[id] = withLabel(c, t)
	}
	return nil
}
