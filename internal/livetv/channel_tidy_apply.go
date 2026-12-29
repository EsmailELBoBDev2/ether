package livetv

import (
	"context"
	"time"
	"unicode/utf8"
)

type tidyPlan struct {
	clean tidyMatcher
	index *channelLogoIndex
	now   time.Time

	groups map[tidyGroup]*labelGroup
}

func (s *Service) compileTidy(ctx context.Context, p tidyPolicy, idx *channelLogoIndex, now time.Time) (*tidyPlan, error) {
	owners, err := s.tidyOwners(ctx, p.Clean)
	if err != nil {
		return nil, err
	}
	return &tidyPlan{clean: compileTidyScope(p.Clean, owners), index: idx, now: now}, nil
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

// decorate always starts from the latest imported values. Only the two
// automatic fields are reversible; independent owner edits remain in place.
func (p *tidyPlan) decorate(c Channel, flags ChannelTidy, guideLogo string) (Channel, error) {
	target := targetFromChannel(c)
	clean := !flags.KeepOriginal && p.clean.matches(target)
	locked := ownerNamed(c)
	if flags.CleanName {
		c.Name, c.ProviderName = c.sourceName(), ""
	}
	if flags.CleanLogo {
		c.Logo, c.LogoMatched = c.ProviderLogo, false
	}
	flags.CleanName, flags.CleanLogo, flags.Heading = false, false, false
	if !clean {
		c.Tidy = flags.sparse()
		return c, nil
	}
	raw := c.sourceName()
	label := readChannelLabel(raw, p.now, nil)
	next := raw
	flags.Heading = clean && label.Heading && !locked
	if clean && !label.Empty && !label.Heading && label.EventTitle == "" && label.Clean != "" {
		next = p.groups[labelGroupKey(c)].clean(label, raw)
	}

	if !locked && next != "" && next != raw && utf8.RuneCountInString(next) <= 200 {
		c.Name, c.ProviderName = next, raw
		flags.CleanName = true
	}
	if c.Logo == "" && !c.CustomLogo && (clean && !label.Empty && !label.Radio && !label.Continuous && label.EventTitle == "") {
		logo := p.index.exact(next)
		if guideLogo != "" {
			if logo != "" && logo != guideLogo {
				logo = ""
			} else {
				logo = guideLogo
			}
		}
		if validHTTP(logo) {
			c.Logo, c.LogoMatched, flags.CleanLogo = logo, true, true
		}
	}
	c.Tidy = flags.sparse()
	return c, nil
}

func tidyFlags(c Channel) ChannelTidy {
	if c.Tidy != nil {
		return *c.Tidy
	}
	return ChannelTidy{}
}

func (p *tidyPlan) imported(src Source, stored []Channel, g XMLGuide, old map[string]Channel) error {
	if p == nil {
		return nil
	}
	p.prepareGroups(stored)
	for i, c := range stored {
		if !tidyEligible(c) {
			continue
		}
		t := targetFromChannel(c)
		if c.Tidy == nil && !p.clean.matches(t) {
			continue
		}
		prev := old[c.ID]
		var logo string
		if guideSource(c) == src.ID {
			logo = g.Channels[c.GuideID].Logo
		}
		value, err := p.decorate(c, tidyFlags(c), logo)
		if err != nil {
			return err
		}
		if p.index == nil && value.Logo == "" && !value.CustomLogo && prev.Tidy != nil && prev.Tidy.CleanLogo && prev.sourceName() == value.sourceName() && prev.Name == value.Name && prev.GuideID == value.GuideID && p.clean.matches(t) && !tidyFlags(value).KeepOriginal {
			flags := tidyFlags(value)
			flags.CleanLogo = true
			value.Logo, value.LogoMatched, value.Tidy = prev.Logo, true, flags.sparse()
		}
		stored[i] = value
	}
	return nil
}

func labelGroupKey(c Channel) tidyGroup { return tidyGroup{SourceID: c.SourceID, Group: c.Group} }

// Recompute only from this source's actual groups. The preview and refresh
// must see peers even if the requested page contains just one of them.
func (p *tidyPlan) prepareGroups(list []Channel) {
	p.prepareGroupPage(len(list), nil, func(i int) tidyPeer {
		c := &list[i]
		return tidyPeer{target: targetFromChannel(*c), name: c.Name, raw: c.sourceName(), eligible: tidyEligible(*c), fixed: ownerNamed(*c) || tidyFlags(*c).KeepOriginal}
	})
}

// The console already keeps the label, rule target and owner provenance.
// Full channels are needed only for the page being painted or written.
type tidyPeer struct {
	target          channelRuleTarget
	name, raw       string
	eligible, fixed bool
}

func (p *tidyPlan) prepareGroupPage(n int, page map[tidyGroup]bool, read func(int) tidyPeer) {
	if !p.clean.all && len(p.clean.providers)+len(p.clean.owners) == 0 {
		return
	}
	p.groups = map[tidyGroup]*labelGroup{}
	for i := 0; i < n; i++ {
		c := read(i)
		key := tidyGroup{SourceID: c.target.SourceID, Group: c.target.Group}
		if !c.eligible || (page != nil && !page[key]) || !p.clean.matches(c.target) {
			continue
		}
		if p.groups[key] == nil {
			p.groups[key] = &labelGroup{}
		}
		p.groups[key].observe(c.raw)
	}
	for i := 0; i < n; i++ {
		c := read(i)
		g := p.groups[tidyGroup{SourceID: c.target.SourceID, Group: c.target.Group}]
		if g == nil || !c.eligible {
			continue
		}
		if c.fixed || !p.clean.matches(c.target) {
			g.count(c.name)
			continue
		}
		l := readChannelLabel(c.raw, p.now, nil)
		g.count(g.proposed(l))
	}
}
