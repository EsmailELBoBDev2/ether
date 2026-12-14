package livetv

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"
)

// ChannelInputMerge configures regex/pattern-based stream merging on a target
// IPTV channel. Matching imported channels attach their streams to the target
// channel's StreamSources (up to MaxChannelInputs) and are optionally hidden as
// standalone lineup entries without deleting their stored channel rows.
type ChannelInputMerge struct {
	Rules          []OwnerGroupRule `json:"rules,omitempty"`
	Match          string           `json:"match,omitempty"`
	HideDuplicates *bool            `json:"hideDuplicates,omitempty"`
}

func (m *ChannelInputMerge) hideDuplicatesEnabled() bool {
	return m != nil && (m.HideDuplicates == nil || *m.HideDuplicates)
}

func hasInputMergeRules(c Channel) bool {
	return c.Kind == "iptv" && c.InputMerge != nil && len(c.InputMerge.Rules) > 0
}

func hasMergedStreamSources(c Channel) bool {
	for i := range c.StreamSources {
		if c.StreamSources[i].MergedFrom != "" {
			return true
		}
	}
	return false
}

func normalizeChannelInputMerge(m *ChannelInputMerge) (*ChannelInputMerge, error) {
	if m == nil || len(m.Rules) == 0 {
		return nil, nil
	}
	rules, match, err := validateOwnerGroupRules(m.Rules, m.Match, false)
	if err != nil {
		return nil, err
	}
	if len(rules) == 0 {
		return nil, nil
	}
	var hide *bool
	if m.HideDuplicates != nil && !*m.HideDuplicates {
		v := false
		hide = &v
	}
	return &ChannelInputMerge{
		Rules:          rules,
		Match:          match,
		HideDuplicates: hide,
	}, nil
}

// Quality tiers ordered best-first: 4K/UHD > FHD/1080 > HD/720 > untagged > SD.
const (
	qualityTier4K      = 0
	qualityTierFHD     = 1
	qualityTierHD      = 2
	qualityTierUnknown = 3
	qualityTierSD      = 4
)

func streamQualityTier(names ...string) (int, string) {
	best := qualityTierUnknown
	sawSD := false
	for _, raw := range names {
		if raw == "" {
			continue
		}
		lower := strings.ToLower(raw)
		start := -1
		for i := 0; i <= len(lower); i++ {
			var ch byte
			if i < len(lower) {
				ch = lower[i]
			}
			isAlnum := (ch >= 'a' && ch <= 'z') || (ch >= '0' && ch <= '9')
			if isAlnum {
				if start < 0 {
					start = i
				}
				continue
			}
			if start < 0 {
				continue
			}
			tok := lower[start:i]
			start = -1
			tier, isMarker, _ := classifyQualityToken(tok)
			if !isMarker {
				continue
			}
			switch tier {
			case qualityTier4K:
				return qualityTier4K, "4K"
			case qualityTierFHD:
				if qualityTierFHD < best {
					best = qualityTierFHD
				}
			case qualityTierHD:
				if qualityTierHD < best {
					best = qualityTierHD
				}
			case qualityTierSD:
				sawSD = true
			}
		}
	}
	switch best {
	case qualityTierFHD:
		return qualityTierFHD, "FHD"
	case qualityTierHD:
		return qualityTierHD, "HD"
	default:
		if sawSD {
			return qualityTierSD, "SD"
		}
		return qualityTierUnknown, ""
	}
}

func sourcePriorityKey(s Source) int {
	if s.Priority > 0 {
		return s.Priority
	}
	return 1 << 30
}

func sortSourcesByPriority(srcs []Source) {
	sort.SliceStable(srcs, func(i, j int) bool {
		pi, pj := sourcePriorityKey(srcs[i]), sourcePriorityKey(srcs[j])
		if pi != pj {
			return pi < pj
		}
		return srcs[i].ID < srcs[j].ID
	})
}

const unrankedSourcePriority = 1 << 29

func buildSourcePriorityMaps(srcs []Source) (names map[string]string, ranks map[string]int) {
	ordered := slices.Clone(srcs)
	sortSourcesByPriority(ordered)
	names = make(map[string]string, len(ordered))
	ranks = make(map[string]int, len(ordered))
	for i, s := range ordered {
		if s.Name != "" {
			names[s.ID] = s.Name
		}
		ranks[s.ID] = i + 1
	}
	return names, ranks
}

type compiledChannelMerge struct {
	channelID      string
	hideDuplicates bool
	compiled       *compiledOwnerGroup
}

// inputMergeIndex caches compiled channel input merge rules per
// livetv_channel_epoch generation so preview and reconciliation reuse compiled
// regexes across calls within the same lineup epoch.
type inputMergeIndex struct {
	rev         int64
	targets     map[string]compiledChannelMerge
	sourceNames map[string]string
	sourceRanks map[string]int
}

func compileInputMergeIndex(rev int64, cs []Channel, srcs []Source) *inputMergeIndex {
	names, ranks := buildSourcePriorityMaps(srcs)
	targets := map[string]compiledChannelMerge{}
	for i := range cs {
		c := cs[i]
		if !hasInputMergeRules(c) {
			continue
		}
		cg := compileSingleOwnerGroupBestEffort(OwnerGroup{
			Rules: c.InputMerge.Rules,
			Match: c.InputMerge.Match,
		}, names)
		targets[c.ID] = compiledChannelMerge{
			channelID:      c.ID,
			hideDuplicates: c.InputMerge.hideDuplicatesEnabled(),
			compiled:       cg,
		}
	}
	return &inputMergeIndex{
		rev:         rev,
		targets:     targets,
		sourceNames: names,
		sourceRanks: ranks,
	}
}

func (s *Service) getCachedInputMergeIndex(rev int64) *inputMergeIndex {
	s.inputMergeMu.Lock()
	defer s.inputMergeMu.Unlock()
	if s.inputMergeIdx != nil && s.inputMergeRev == rev {
		return s.inputMergeIdx
	}
	return nil
}

func (s *Service) setCachedInputMergeIndex(idx *inputMergeIndex) {
	if idx == nil {
		return
	}
	s.inputMergeMu.Lock()
	s.inputMergeIdx = idx
	s.inputMergeRev = idx.rev
	s.inputMergeMu.Unlock()
}

func (s *Service) invalidateInputMergeIndex() {
	s.inputMergeMu.Lock()
	s.inputMergeIdx = nil
	s.inputMergeRev = 0
	s.inputMergeMu.Unlock()
}

func (s *Service) sourcesTx(ctx context.Context, q interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}) ([]Source, error) {
	rows, err := q.QueryContext(ctx, `SELECT data FROM livetv_sources ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Source
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		src, _, err := s.decodeSource(raw)
		if err != nil {
			return nil, err
		}
		out = append(out, src)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sortSourcesByPriority(out)
	return out, nil
}

// channelOwnBaseStreams returns configured inputs, excluding derived backups.
func channelOwnBaseStreams(c Channel) []StreamSource {
	if len(c.StreamSources) == 0 {
		// Legacy channels stored just their own StreamURL.
		if !validStreamURL(strings.TrimSpace(c.StreamURL)) {
			return nil
		}
		id, name := stableID(c.ID, "primary"), "Primary stream"
		if c.SourceID != "" {
			id, name = stableID(c.ID, "playlist"), "Imported stream"
		}
		return []StreamSource{{ID: id, Name: name, URL: strings.TrimSpace(c.StreamURL), Enabled: true}}
	}
	var own []StreamSource
	for _, src := range c.StreamSources {
		if src.MergedFrom == "" && src.AutoFrom == "" {
			own = append(own, src)
		}
	}
	return own
}

func effectiveInputSourceID(target Channel, src StreamSource) string {
	if src.AuthSourceID != "" {
		return src.AuthSourceID
	}
	if target.SourceID != "" && (src.ID == stableID(target.ID, "playlist") || src.ID == stableID(target.ID, "primary")) {
		return target.SourceID
	}
	return ""
}

type mergeInputCandidate struct {
	input        StreamSource
	channel      *Channel
	donorInputID string
	sourceID     string
	sourceRank   int
	qualityRank  int
	quality      string
	ownPrimary   bool
	saved        bool
	included     bool
}

type channelMergePlan struct {
	candidates []mergeInputCandidate
	matchCount int
}

func orderedMergeChannels(cs []Channel) []Channel {
	donors := iptvOnly(cs)
	slices.SortFunc(donors, func(a, b Channel) int {
		if cmp := parseNumberKey(a.Number).compare(parseNumberKey(b.Number)); cmp != 0 {
			return cmp
		}
		return strings.Compare(a.ID, b.ID)
	})
	return donors
}

func planChannelMerge(target *Channel, donors []Channel, rule *compiledOwnerGroup, ranks map[string]int) channelMergePlan {
	var plan channelMergePlan
	usedIDs := map[string]bool{}
	nativeURLs := map[string]bool{}
	previous := make(map[string]StreamSource, len(target.StreamSources))
	for _, src := range target.StreamSources {
		if src.MergedFrom != "" {
			previous[src.ID] = src
		}
	}
	rank := func(input StreamSource, channel *Channel, donorInputID string, ownPrimary, saved bool, qualityNames ...string) mergeInputCandidate {
		sourceID := effectiveInputSourceID(*target, input)
		sourceRank := unrankedSourcePriority
		if sourceID != "" {
			sourceRank = unrankedSourcePriority - 1
			if r, ok := ranks[sourceID]; ok {
				sourceRank = r
			}
		}
		qualityRank, quality := streamQualityTier(qualityNames...)
		return mergeInputCandidate{
			input: input, channel: channel, donorInputID: donorInputID, sourceID: sourceID,
			sourceRank: sourceRank, qualityRank: qualityRank, quality: quality,
			ownPrimary: ownPrimary, saved: saved,
		}
	}

	for _, src := range channelOwnBaseStreams(*target) {
		src.URL = strings.TrimSpace(src.URL)
		if !validStreamURL(src.URL) {
			continue
		}
		if src.ID == "" {
			src.ID = stableID(target.ID, src.URL)
		}
		usedIDs[src.ID], nativeURLs[src.URL] = true, true
		primary := src.ID == stableID(target.ID, "playlist") || src.ID == stableID(target.ID, "primary")
		names := []string{src.Name}
		if primary {
			names = append(names, target.TvgName, target.Name)
		}
		plan.candidates = append(plan.candidates, rank(src, target, "", primary, true, names...))
	}
	native := slices.Clone(plan.candidates)

	for i := range donors {
		donor := &donors[i]
		if donor.ID == target.ID || hasInputMergeRules(*donor) || !rule.matchesChannel(*donor) {
			continue
		}
		matched := false
		for _, src := range channelOwnBaseStreams(*donor) {
			src.URL = strings.TrimSpace(src.URL)
			if !validStreamURL(src.URL) {
				continue
			}
			matched = true
			if nativeURLs[src.URL] {
				continue
			}
			id := "merge-" + stableID(donor.ID, src.ID)
			if isAddonInput(src.ID) {
				id = AddonInputPrefix + id
			}
			// Native input IDs can be owner supplied. Keep those IDs even if
			// one happens to equal a generated attachment ID.
			for suffix := 1; usedIDs[id]; suffix++ {
				id = fmt.Sprintf("%s-%d", id, suffix)
			}
			usedIDs[id] = true
			input, saved := syncMergedDonorInput(*donor, src, id, previous)
			plan.candidates = append(plan.candidates, rank(input, donor, src.ID, false, saved, input.Name, donor.Name, donor.TvgName))
		}
		if matched {
			plan.matchCount++
		}
	}

	sort.SliceStable(plan.candidates, func(i, j int) bool {
		a, b := plan.candidates[i], plan.candidates[j]
		if a.sourceRank != b.sourceRank {
			return a.sourceRank < b.sourceRank
		}
		if a.qualityRank != b.qualityRank {
			return a.qualityRank < b.qualityRank
		}
		return a.ownPrimary && !b.ownPrimary
	})

	// The owner's inputs keep their relative order even when an attachment
	// takes first place. Reserve their slots before selecting donor feeds.
	available := MaxChannelInputs - len(native)
	nextNative := 0
	seenURLs := make(map[string]bool, len(plan.candidates))
	plan.candidates = slices.DeleteFunc(plan.candidates, func(c mergeInputCandidate) bool {
		if seenURLs[c.input.URL] {
			return true
		}
		seenURLs[c.input.URL] = true
		return false
	})
	var firstIncluded *mergeInputCandidate
	hasEnabled := false
	for i := range plan.candidates {
		c := &plan.candidates[i]
		if c.input.MergedFrom == "" {
			if target.OwnerStreamSources {
				*c = native[nextNative]
				nextNative++
			}
			c.included = true
		} else if available > 0 {
			c.included = true
			available--
		}
		if c.included {
			if firstIncluded == nil {
				firstIncluded = c
			}
			hasEnabled = hasEnabled || c.input.Enabled
		}
	}
	if target.Enabled && !hasEnabled && firstIncluded != nil {
		firstIncluded.input.Enabled = true
	}
	return plan
}

func syncMergedDonorInput(donor Channel, donorSrc StreamSource, id string, prev map[string]StreamSource) (StreamSource, bool) {
	name := strings.TrimSpace(donor.Name)
	if donorSrc.Name != "" && donorSrc.Name != "Imported stream" && donorSrc.Name != "Primary stream" {
		name = strings.TrimSpace(donorSrc.Name)
	}
	if name == "" {
		name = "Imported stream"
	}

	existing, saved := prev[id]
	if !saved {
		// Older rows kept the donor input ID as-is. Match that row only
		// when it was attached from this same donor.
		existing, saved = prev[donorSrc.ID]
	}
	saved = saved && existing.MergedFrom == donor.ID
	return StreamSource{
		ID:           id,
		Name:         name,
		URL:          donorSrc.URL,
		Enabled:      !saved || existing.Enabled,
		AuthSourceID: donor.SourceID,
		MergedFrom:   donor.ID,
		Headers:      CleanInputHeaders(donorSrc.Headers),
	}, saved
}

func needsMergeReconcile(cs []Channel) bool {
	for i := range cs {
		if hasInputMergeRules(cs[i]) || cs[i].MergedInto != "" || hasMergedStreamSources(cs[i]) {
			return true
		}
	}
	return false
}

// reconcileChannelInputMerges evaluates all target channels' InputMerge rules
// against the IPTV channel universe, mutates cs in place, and returns the
// indices of channels whose persisted JSON changed.
func reconcileChannelInputMerges(cs []Channel, srcs []Source, cached *inputMergeIndex) []int {
	if !needsMergeReconcile(cs) {
		return nil
	}
	before := make([][]byte, len(cs))
	for i := range cs {
		before[i], _ = json.Marshal(cs[i])
	}

	if cached == nil {
		cached = compileInputMergeIndex(0, cs, srcs)
	}
	donors := orderedMergeChannels(cs)
	byID := make(map[string]int, len(cs))
	for i := range cs {
		byID[cs[i].ID] = i
		cs[i].MergedInto = ""
	}

	// A donor retained by multiple targets belongs to the first target in
	// number/ID order that hides its duplicates.
	for _, channel := range donors {
		target := &cs[byID[channel.ID]]
		entry, active := cached.targets[target.ID]
		if !active || entry.compiled == nil {
			if hasMergedStreamSources(*target) {
				setMergedPlayback(target, channelOwnBaseStreams(*target))
			}
			continue
		}

		plan := planChannelMerge(target, donors, entry.compiled, cached.sourceRanks)
		inputs := make([]StreamSource, 0, min(len(plan.candidates), MaxChannelInputs))
		for _, c := range plan.candidates {
			if !c.included {
				continue
			}
			inputs = append(inputs, c.input)
			if entry.hideDuplicates && c.input.Enabled && c.input.MergedFrom != "" {
				donor := &cs[byID[c.input.MergedFrom]]
				if donor.MergedInto == "" {
					donor.MergedInto = target.ID
				}
			}
		}
		setMergedPlayback(target, inputs)
	}

	var changed []int
	for i := range cs {
		after, err := json.Marshal(cs[i])
		if err != nil || !bytes.Equal(before[i], after) {
			changed = append(changed, i)
		}
	}
	return changed
}

func setMergedPlayback(target *Channel, inputs []StreamSource) {
	target.StreamSources = inputs
	target.StreamURL = ""
	if len(inputs) == 0 {
		// A legacy lossy merge may already have discarded every native
		// input. Its old playback URL belongs to a donor.
		target.Enabled = false
		return
	}
	for i := range inputs {
		inputs[i].Priority = i
		if target.StreamURL == "" && inputs[i].Enabled {
			target.StreamURL = inputs[i].URL
		}
	}
	if target.Enabled && target.StreamURL == "" {
		inputs[0].Enabled = true
		target.StreamURL = inputs[0].URL
	}
}

// reconcileImportedMerges runs inside importSource's transaction before
// writeSourceChannels marshals stored. It updates stored in-place for src.ID
// channels and writes any affected channels on other sources inside tx,
// returning the rows it wrote for them.
func (s *Service) reconcileImportedMerges(ctx context.Context, tx *sql.Tx, src Source, stored []Channel, old []Channel) (bool, []string, map[string][]byte, error) {
	if !needsMergeReconcile(stored) && !needsMergeReconcile(old) {
		return false, nil, nil, nil
	}
	srcs, err := s.sourcesTx(ctx, tx)
	if err != nil {
		return false, nil, nil, err
	}
	foundSrc := false
	for i := range srcs {
		if srcs[i].ID == src.ID {
			srcs[i] = src
			foundSrc = true
			break
		}
	}
	if !foundSrc {
		srcs = append(srcs, src)
		sortSourcesByPriority(srcs)
	}

	universe := make([]Channel, 0, len(stored)+len(old))
	universe = append(universe, stored...)
	otherBase := len(stored)
	otherOld := make(map[string]Channel)
	for _, c := range old {
		if c.SourceID == src.ID {
			continue
		}
		otherOld[c.ID] = c
		universe = append(universe, c)
	}

	changedIdx := reconcileChannelInputMerges(universe, srcs, nil)
	copy(stored, universe[:otherBase])

	crossChanged := false
	var invalidated []string
	var written map[string][]byte
	for _, idx := range changedIdx {
		if idx < otherBase {
			continue
		}
		crossChanged = true
		updated := universe[idx]
		b, err := json.Marshal(updated)
		if err != nil {
			return false, nil, nil, err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO livetv_channels(id,data) VALUES(?,?) ON CONFLICT(id) DO UPDATE SET data=excluded.data`, updated.ID, b); err != nil {
			return false, nil, nil, err
		}
		if written == nil {
			written = map[string][]byte{}
		}
		written[updated.ID] = b
		if prev, ok := otherOld[updated.ID]; ok && prev.StreamURL != updated.StreamURL {
			invalidated = append(invalidated, updated.ID)
		}
	}
	s.invalidateInputMergeIndex()
	return crossChanged, invalidated, written, nil
}

// reconcileInputMergesTx reconciles all stored channels' merge rules inside tx,
// returning the IDs of channels whose active StreamURL changed.
func (s *Service) reconcileInputMergesTx(ctx context.Context, tx *sql.Tx) (changed bool, invalidated []string, err error) {
	all, err := channels(ctx, tx)
	if err != nil {
		return false, nil, err
	}
	if !needsMergeReconcile(all) {
		return false, nil, nil
	}
	srcs, err := s.sourcesTx(ctx, tx)
	if err != nil {
		return false, nil, err
	}
	prevStreamURL := make(map[string]string, len(all))
	for _, c := range all {
		prevStreamURL[c.ID] = c.StreamURL
	}
	changedIdx := reconcileChannelInputMerges(all, srcs, nil)
	for _, idx := range changedIdx {
		updated := all[idx]
		b, err := json.Marshal(updated)
		if err != nil {
			return false, nil, err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO livetv_channels(id,data) VALUES(?,?) ON CONFLICT(id) DO UPDATE SET data=excluded.data`, updated.ID, b); err != nil {
			return false, nil, err
		}
		if prevStreamURL[updated.ID] != updated.StreamURL {
			invalidated = append(invalidated, updated.ID)
		}
	}
	s.invalidateInputMergeIndex()
	return len(changedIdx) > 0, invalidated, nil
}

// saveChannelWithMerges persists c and reconciles input merges across stored
// channels atomically when merge rules or merged state are involved.
func (s *Service) saveChannelWithMerges(ctx context.Context, c *Channel) ([]string, error) {
	tx, err := s.o.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	if err := s.lockChannelWriter(ctx, tx); err != nil {
		return nil, err
	}

	all, err := channels(ctx, tx)
	if err != nil {
		return nil, err
	}
	c.Archive = nil
	replaced := false
	needReconcile := hasInputMergeRules(*c) || c.MergedInto != "" || hasMergedStreamSources(*c)
	prevStreamURL := make(map[string]string, len(all)+1)
	for i := range all {
		prevStreamURL[all[i].ID] = all[i].StreamURL
		if all[i].ID == c.ID {
			if hasInputMergeRules(all[i]) || all[i].MergedInto != "" || hasMergedStreamSources(all[i]) {
				needReconcile = true
			}
			if c.Kind == "iptv" && (c.SourceID == "" || c.SourceID == all[i].SourceID) {
				if all[i].ProviderNumber != "" && all[i].Number == all[i].ProviderNumber && c.Number == c.ProviderNumber {
					c.Number = all[i].Number
				}
				if all[i].ProviderGuideID != "" && all[i].GuideSourceID == "" && all[i].GuideID == all[i].ProviderGuideID && c.GuideSourceID == "" && c.GuideID == c.ProviderGuideID {
					c.GuideID = all[i].GuideID
				}
				c.SourceID = all[i].SourceID
				c.Archive = all[i].Archive
				c.ProviderAdult = all[i].ProviderAdult
				if all[i].SourceID != "" {
					if !all[i].CustomLogo && all[i].Logo == all[i].ProviderLogo && !c.CustomLogo && c.ProviderLogo != "" && c.Logo == c.ProviderLogo {
						c.Logo = all[i].Logo
						c.LogoMatched = all[i].LogoMatched
					} else if c.Logo != all[i].Logo {
						c.LogoMatched = false
						c.CustomLogo = all[i].ProviderLogo == "" || c.Logo != all[i].ProviderLogo
					} else if all[i].CustomLogo {
						c.CustomLogo = true
					}
				}
				c.ProviderNumber = all[i].ProviderNumber
				c.ProviderGuideID = all[i].ProviderGuideID
				c.ProviderLogo = all[i].ProviderLogo
			}
			all[i] = *c
			replaced = true
		} else if hasInputMergeRules(all[i]) || all[i].MergedInto == c.ID {
			needReconcile = true
		}
	}
	if !replaced {
		all = append(all, *c)
	}
	if c.SourceID != "" {
		if err := s.lockSourceEdits(ctx, tx, []string{c.SourceID}); err != nil {
			return nil, err
		}
	}

	if !needReconcile {
		b, err := json.Marshal(*c)
		if err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO livetv_channels(id,data) VALUES(?,?) ON CONFLICT(id) DO UPDATE SET data=excluded.data`, c.ID, b); err != nil {
			return nil, err
		}
		if err := tx.Commit(); err != nil {
			return nil, err
		}
		return []string{c.ID}, nil
	}

	srcs, err := s.sourcesTx(ctx, tx)
	if err != nil {
		return nil, err
	}
	changedIdx := reconcileChannelInputMerges(all, srcs, nil)
	writtenC := false
	invalidated := []string{c.ID}
	for _, idx := range changedIdx {
		updated := all[idx]
		if updated.ID == c.ID {
			*c = updated
			writtenC = true
		}
		b, err := json.Marshal(updated)
		if err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO livetv_channels(id,data) VALUES(?,?) ON CONFLICT(id) DO UPDATE SET data=excluded.data`, updated.ID, b); err != nil {
			return nil, err
		}
		if updated.ID != c.ID && prevStreamURL[updated.ID] != updated.StreamURL {
			invalidated = append(invalidated, updated.ID)
		}
	}
	if !writtenC {
		for i := range all {
			if all[i].ID == c.ID {
				*c = all[i]
				break
			}
		}
		b, err := json.Marshal(*c)
		if err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO livetv_channels(id,data) VALUES(?,?) ON CONFLICT(id) DO UPDATE SET data=excluded.data`, c.ID, b); err != nil {
			return nil, err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE livetv_channel_epoch SET generation=generation+1 WHERE id=1`); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	s.invalidateInputMergeIndex()
	return invalidated, nil
}

type SourceOrderRequest struct {
	IDs []string `json:"ids"`
}

// SetSourceOrder persists the owner's provider failover priority order and
// re-orders merged StreamSources on affected channels.
func (s *Service) SetSourceOrder(ctx context.Context, ids []string) ([]Source, error) {
	tx, err := s.o.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	if err := s.lockChannelWriter(ctx, tx); err != nil {
		return nil, err
	}

	srcs, err := s.sourcesTx(ctx, tx)
	if err != nil {
		return nil, err
	}
	allSourceIDs := make([]string, len(srcs))
	for i, src := range srcs {
		allSourceIDs[i] = src.ID
	}
	if err := s.lockSourceEdits(ctx, tx, allSourceIDs); err != nil {
		return nil, err
	}
	if err != nil {
		return nil, err
	}
	byID := make(map[string]Source, len(srcs))
	for _, src := range srcs {
		byID[src.ID] = src
	}

	ordered := make([]Source, 0, len(srcs))
	seen := make(map[string]bool, len(srcs))
	for _, rawID := range ids {
		id := strings.TrimSpace(rawID)
		if id == "" || seen[id] {
			continue
		}
		if src, ok := byID[id]; ok {
			seen[id] = true
			ordered = append(ordered, src)
		}
	}
	for _, src := range srcs {
		if !seen[src.ID] {
			ordered = append(ordered, src)
		}
	}

	anyChanged := false
	for i := range ordered {
		want := i + 1
		if ordered[i].Priority == want {
			continue
		}
		ordered[i].Priority = want
		b, err := s.encodeSource(ordered[i])
		if err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE livetv_sources SET data=? WHERE id=?`, b, ordered[i].ID); err != nil {
			return nil, err
		}
		anyChanged = true
	}

	channelsChanged, invalidated, err := s.reconcileInputMergesTx(ctx, tx)
	if err != nil {
		return nil, err
	}
	autoChanged, autoInv, err := s.reconcileAutoBackupsTx(ctx, tx, 0, nil)
	if err != nil {
		return nil, err
	}
	channelsChanged = channelsChanged || autoChanged
	invalidated = append(invalidated, autoInv...)
	if anyChanged || channelsChanged {
		if _, err := tx.ExecContext(ctx, `UPDATE livetv_channel_epoch SET generation=generation+1 WHERE id=1`); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	if anyChanged || channelsChanged {
		s.invalidateInputMergeIndex()
		for _, cid := range invalidated {
			s.invalidate(cid, "")
		}
		s.bumpLineup()
	}
	return s.Sources(ctx)
}

type ChannelMergePreviewRequest struct {
	ChannelID string           `json:"channelId,omitempty"`
	Name      string           `json:"name,omitempty"`
	SourceID  string           `json:"sourceId,omitempty"`
	StreamURL string           `json:"streamUrl,omitempty"`
	Rules     []OwnerGroupRule `json:"rules"`
	Match     string           `json:"match,omitempty"`
}

type ChannelMergePreviewItem struct {
	ID             string    `json:"id"`
	ChannelID      string    `json:"channelId"`
	Name           string    `json:"name"`
	Group          string    `json:"group,omitempty"`
	GuideID        string    `json:"guideId,omitempty"`
	SourceID       string    `json:"sourceId,omitempty"`
	SourceName     string    `json:"sourceName,omitempty"`
	SourcePriority int       `json:"sourcePriority,omitempty"`
	Quality        string    `json:"quality,omitempty"`
	Primary        bool      `json:"primary,omitempty"`
	Included       bool      `json:"included"`
	State          string    `json:"state"`
	Failures       int       `json:"failures,omitempty"`
	LastPlayed     time.Time `json:"lastPlayed,omitempty"`
	RetryAfter     time.Time `json:"retryAfter,omitempty"`
	LastError      string    `json:"lastError,omitempty"`
}

type ChannelMergePreviewResult struct {
	MatchCount int                       `json:"matchCount"`
	TotalFeeds int                       `json:"totalFeeds"`
	MaxInputs  int                       `json:"maxInputs"`
	Inputs     []ChannelMergePreviewItem `json:"inputs"`
}

// PreviewChannelMerge evaluates candidate merge rules against stored IPTV
// channels and returns matched feeds in resolved provider + quality failover
// order with their current health state.
func (s *Service) PreviewChannelMerge(ctx context.Context, req ChannelMergePreviewRequest) (ChannelMergePreviewResult, error) {
	rules, match, err := validateOwnerGroupRules(req.Rules, req.Match, true)
	if err != nil {
		return ChannelMergePreviewResult{}, err
	}
	res := ChannelMergePreviewResult{
		MaxInputs: MaxChannelInputs,
		Inputs:    []ChannelMergePreviewItem{},
	}
	if len(rules) == 0 {
		return res, nil
	}

	var rev int64
	_ = s.o.DB.QueryRowContext(ctx, `SELECT generation FROM livetv_channel_epoch WHERE id=1`).Scan(&rev)

	all, err := s.Channels(ctx)
	if err != nil {
		return ChannelMergePreviewResult{}, err
	}
	var names map[string]string
	var ranks map[string]int
	if cached := s.getCachedInputMergeIndex(rev); cached != nil && rev > 0 {
		names = cached.sourceNames
		ranks = cached.sourceRanks
	} else {
		srcs, err := s.sourcesTx(ctx, s.o.DB)
		if err != nil {
			return ChannelMergePreviewResult{}, err
		}
		idx := compileInputMergeIndex(rev, all, srcs)
		if rev > 0 {
			s.setCachedInputMergeIndex(idx)
		}
		names = idx.sourceNames
		ranks = idx.sourceRanks
	}

	cg, err := compileSingleOwnerGroup(OwnerGroup{Rules: rules, Match: match}, names)
	if err != nil {
		return ChannelMergePreviewResult{}, fmt.Errorf("invalid merge rules: %w", err)
	}

	var target Channel
	for _, c := range all {
		if c.Kind == "iptv" && c.ID == req.ChannelID {
			target = c
			break
		}
	}
	if target.ID == "" {
		target = Channel{ID: req.ChannelID, Kind: "iptv", Enabled: true}
		if target.ID == "" {
			target.ID = "preview"
		}
	}
	if name := strings.TrimSpace(req.Name); name != "" {
		target.Name = name
	}
	if sourceID := strings.TrimSpace(req.SourceID); sourceID != "" {
		target.SourceID = sourceID
	}
	if url := strings.TrimSpace(req.StreamURL); url != "" && url != redactedSecret {
		target.StreamURL = url
	}

	plan := planChannelMerge(&target, orderedMergeChannels(all), cg, ranks)
	for _, c := range plan.candidates {
		src := c.input
		healthChannelID, healthInput := target.ID, src
		own := src.MergedFrom == ""
		if !own && !c.saved {
			healthChannelID, healthInput.ID = c.channel.ID, c.donorInputID
		}
		st := s.sourceStatus(healthChannelID, healthInput)
		displayName := src.Name
		if own && (displayName == "" || displayName == "Imported stream" || displayName == "Primary stream") && target.Name != "" {
			displayName = target.Name
		}
		res.Inputs = append(res.Inputs, ChannelMergePreviewItem{
			ID:             src.ID,
			ChannelID:      c.channel.ID,
			Name:           displayName,
			Group:          c.channel.Group,
			GuideID:        c.channel.GuideID,
			SourceID:       c.sourceID,
			SourceName:     names[c.sourceID],
			SourcePriority: ranks[c.sourceID],
			Quality:        c.quality,
			Primary:        own,
			Included:       c.included,
			State:          st.State,
			Failures:       st.Failures,
			LastPlayed:     st.LastPlayed,
			RetryAfter:     st.RetryAfter,
			LastError:      st.LastError,
		})
	}
	res.MatchCount = plan.matchCount
	res.TotalFeeds = len(res.Inputs)
	return res, nil
}
