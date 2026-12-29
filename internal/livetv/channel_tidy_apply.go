package livetv

import (
	"context"
	"hash/maphash"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

type tidyPlan struct {
	clean tidyMatcher
	index *channelLogoIndex
	now   time.Time
}

func (s *Service) compileTidy(ctx context.Context, p tidyPolicy, idx *channelLogoIndex, now time.Time) (*tidyPlan, error) {
	owners, err := s.tidyOwners(ctx, p.Clean)
	if err != nil {
		return nil, err
	}
	matcher := compileTidyScope(p.Clean, owners)
	matcher.exceptions(p.Exceptions)
	matcher.keep, matcher.allow = p.Keep, p.Allow
	return &tidyPlan{clean: matcher, index: idx, now: now}, nil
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
type nameReservation struct {
	group tidyGroup
	name  string
}

type tidyLookup struct {
	// A manual spelling takes precedence immediately while sibling evidence
	// is rebuilt. These entries expire with this generation.
	reserved   sync.Map // nameReservation -> channel ID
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
func labelStamp(c ChannelSummary, selected, kept bool, guideLogo string) uint64 {
	return maphash.Comparable(labelSeed, struct {
		ID, Name, ProviderName, Logo, Guide, GuideSource, GuideLogo string
		Selected, Kept, Owner, Custom                               bool
	}{c.ID, c.Name, c.ProviderName, c.Logo, c.GuideID, c.GuideSourceID, guideLogo, selected, kept, c.ownerLabel, c.customLogo})
}

func (l *tidyLookup) show(c Channel) Channel {
	if l == nil {
		return c
	}
	return withLabel(c, l.byID[c.ID])
}
func withLabel(c Channel, label *ChannelTidy) Channel {
	c = rawChannel(c)
	c.labelChecked = true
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
	selected, covered := p.clean.decision(targetFromSummary(c))
	if covered && !selected {
		return &ChannelTidy{KeepOriginal: true}
	}
	if !selected {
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

// An edited checkbox changes collision evidence only inside its provider
// group. Both versions use the same raw rows, mapped artwork and clock.
type previousProjection struct {
	plan   *tidyPlan
	groups map[tidyGroup]bool
	labels *tidyLookup
}

func (s *Service) projectLabels(ctx context.Context, list []ChannelSummary, policy tidyPolicy, idx *channelLogoIndex, before *previousProjection) (*tidyLookup, error) {
	started := time.Now()
	p, err := s.compileTidy(ctx, policy, idx, s.o.Now())
	if err != nil {
		return nil, err
	}
	if before != nil {
		before.plan.now = p.now
		before.labels = &tidyLookup{byID: map[string]*ChannelTidy{}, groups: map[tidyGroup]*groupEvidence{}}
	}
	lookup := &tidyLookup{byID: make(map[string]*ChannelTidy, len(list)), groups: map[tidyGroup]*groupEvidence{}}
	if idx != nil {
		lookup.artwork = idx.revision
	}
	previous := s.tidyIndex.Load()
	groups := map[tidyGroup][]int{}
	artwork := map[guideKey]string{}
	for i := range list {
		c := &list[i]
		if c.SourceID == "" || c.Kind != "iptv" || c.MergedInto != "" {
			continue
		}
		key := tidyGroup{SourceID: c.SourceID, Group: c.Group}
		groups[key] = append(groups[key], i)
		if c.GuideID != "" && !c.customLogo && (c.Logo == "" || c.Tidy != nil && c.Tidy.CleanLogo) && (p.clean.matches(targetFromSummary(*c)) || before != nil && before.groups[key] && before.plan.clean.matches(targetFromSummary(*c))) {
			artwork[guideKey{summaryGuideSource(*c), c.GuideID}] = ""
		}
	}
	// Read each mapped logo once, even when several stations share it.
	// Include it in the group fingerprint so a guide-only import cannot
	// leave the previous artwork on screen.
	if len(artwork) > 0 {
		rows, err := s.o.DB.QueryContext(ctx, `SELECT source_id,guide_id,logo FROM livetv_active_guide_channels WHERE logo<>''`)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var k guideKey
			var logo string
			if err := rows.Scan(&k.source, &k.guide, &logo); err != nil {
				rows.Close()
				return nil, err
			}
			if _, wanted := artwork[k]; wanted {
				artwork[k] = logo
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	logoFor := func(c ChannelSummary) string {
		if c.GuideID == "" {
			return ""
		}
		return artwork[guideKey{summaryGuideSource(c), c.GuideID}]
	}
	projectGroup := func(key tidyGroup, positions []int, p *tidyPlan, lookup *tidyLookup) {
		e := &groupEvidence{}
		active := false
		for _, i := range positions {
			c := rawSummary(list[i])
			selected, covered := p.clean.decision(targetFromSummary(c))
			active = active || selected
			kept := covered && !selected
			e.stamp += labelStamp(c, selected, kept, logoFor(c))
			if kept {
				lookup.byID[c.ID] = &ChannelTidy{KeepOriginal: true}
			}
		}
		if !active {
			return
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
				return
			}
		}
		lookup.groups[key] = e
		lookup.rebuilt++
		g := &e.labelGroup
		labels := make([]channelLabel, len(positions))
		for j, i := range positions {
			c := rawSummary(list[i])
			// The provider's tagging convention is independent of which
			// stations the owner chose to clean.
			if c.ownerLabel {
				// Owner spellings reserve names but never vote on provider tags.
				// Legacy edits without a known original cast no vote.
				if c.ProviderName != "" {
					readGroupLabel(c.ProviderName, p.now, nil, g)
				}
				labels[j] = readChannelLabel(c.Name, p.now, nil)
			} else {
				labels[j] = readGroupLabel(c.Name, p.now, nil, g)
			}
		}
		for j, i := range positions {
			c := rawSummary(list[i])
			if c.ownerLabel || !p.clean.matches(targetFromSummary(c)) {
				g.count(c.Name)
			} else {
				g.count(g.proposed(labels[j]))
			}
		}
		g.freeze()
		for j, i := range positions {
			c := rawSummary(list[i])
			if t := p.presentation(c, labels[j], g, logoFor(c)); t != nil {
				lookup.byID[c.ID] = t
			}
		}
	}
	for key, positions := range groups {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		projectGroup(key, positions, p, lookup)
		if before != nil && before.groups[key] {
			before.labels.artwork = lookup.artwork
			projectGroup(key, positions, before.plan, before.labels)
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
		if automaticName(t) {
			if other, ok := old.reserved.Load(nameReservation{labelGroupKey(c), strings.ToLower(t.DisplayName)}); ok && other != c.ID {
				// Do not attribute the disputed spelling's artwork to another channel.
				t = nil
			}
		}
		cs[id] = withLabel(c, t)
	}
	return nil
}
