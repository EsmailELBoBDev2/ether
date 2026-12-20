package resolver

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/releaseparse"
)

// A positional (Plex) menu names each version by its position (mediaIndex),
// and a Plex app sends back a position it kept from an earlier list. The file
// behind a listed position must therefore not change because of anything the
// viewer did not do: a play, a background verification, a recheck, a restart
// or an expired search cache.
//
// Its rows are a function of four inputs only: the owner's configuration, the
// owner's pin, the viewer's own pick (which moves Auto, never another row),
// and the title's release set (the completed search plus the owner's pin and
// local files). The release set is put into one total order that uses only
// facts of each release's descriptor and the viewer's profile, never its
// health, readiness, seeders, age, probes or play history (stableMenuOrder).
// Every row takes the first file in that order that fits it (positionalPicks).
// A release that joins or leaves the set therefore changes only rows behind
// its own place in that order; every row in front keeps its file.
//
// The list has one layout (positionalLayout): Auto, the configured tiers in
// configured order (always listed, a placeholder until a file fills them),
// then every other listed file in the stable order. Rows that come and go
// with the release set sit behind the rows that never do.

// stableMenuLess orders candidates for a positional menu. pinID leads, then
// the owner's local files, then the profile's static quality keys, the
// resolution, the owner's protocol and indexer preferences, the size, and
// finally the file identity, so the order is total.
func stableMenuLess(a, b candidate, profile core.QualityProfile, pinID string) int {
	if pinID != "" {
		if pa, pb := a.rel.ID == pinID, b.rel.ID == pinID; pa != pb {
			return comparePreferred(pa, pb)
		}
	}
	if c := comparePreferred(a.localFirst, b.localFirst); c != 0 {
		return c
	}
	if c := comparePreferred(!a.identityWeak, !b.identityWeak); c != 0 {
		return c
	}
	if c := comparePreferred(a.seasonEvidence, b.seasonEvidence); c != 0 {
		return c
	}
	if c := comparePreferred(a.preferredStereo, b.preferredStereo); c != 0 {
		return c
	}
	if c := comparePreferred(!releaseparse.IsStereo(a.rel.Info.Stereo3D), !releaseparse.IsStereo(b.rel.Info.Stereo3D)); c != 0 {
		return c
	}
	if c := comparePreferred(!a.belowScore, !b.belowScore); c != 0 {
		return c
	}
	if c := comparePreferred(!a.fallback, !b.fallback); c != 0 {
		return c
	}
	if c := cmp.Compare(a.policy.Fallback, b.policy.Fallback); c != 0 {
		return c
	}
	ta, tb := a.rel.Info.ResolutionTier(), b.rel.Info.ResolutionTier()
	if c := cmp.Compare(core.QualityPosition(profile.QualityOrder, b.rel.Info, tb), core.QualityPosition(profile.QualityOrder, a.rel.Info, ta)); c != 0 {
		return c
	}
	if c := cmp.Compare(b.keys.revision, a.keys.revision); c != 0 {
		return c
	}
	if c := cmp.Compare(b.cf, a.cf); c != 0 {
		return c
	}
	if c := cmp.Compare(tb, ta); c != 0 {
		return c
	}
	if c := comparePreferred(a.keys.protocol, b.keys.protocol); c != 0 {
		return c
	}
	if c := cmp.Compare(a.keys.priority, b.keys.priority); c != 0 {
		return c
	}
	if c := comparePreferred(!a.keys.pack, !b.keys.pack); c != 0 {
		return c
	}
	if a.keys.pack == b.keys.pack {
		if c := cmp.Compare(b.rel.Size, a.rel.Size); c != 0 {
			return c
		}
	}
	return strings.Compare(stableFileIdentity(a.rel), stableFileIdentity(b.rel))
}

// stableFileIdentity names a file the same way on every read.
func stableFileIdentity(r core.Release) string {
	scope := r.SelectedFileScope()
	return fmt.Sprintf("%s\x00%s\x00%s\x00%s\x00%d\x00%t\x00%d\x00%d", r.ID, scope.InfoHash, scope.File, scope.Path, scope.FileIndex, scope.HasFileIndex, scope.Season, scope.Episode)
}

// stableMenuOrder sorts a copy of cands into the positional menu's total order.
func stableMenuOrder(cands []candidate, profile core.QualityProfile, pinID string) []candidate {
	out := slices.Clone(cands)
	slices.SortStableFunc(out, func(a, b candidate) int { return stableMenuLess(a, b, profile, pinID) })
	return out
}

// stableMenuRanks numbers every file of the given ordered lists by its place
// in the stable order (1-based). Files the lists share keep one number.
func stableMenuRanks(profile core.QualityProfile, pinID string, lists ...[]candidate) map[string]int {
	var all []candidate
	seen := map[string]bool{}
	for _, list := range lists {
		for _, c := range list {
			id := stableFileIdentity(c.rel)
			if c.rel.ID == "" || seen[id] {
				continue
			}
			seen[id] = true
			all = append(all, c)
		}
	}
	all = stableMenuOrder(all, profile, pinID)
	ranks := make(map[string]int, len(all))
	for i, c := range all {
		ranks[stableFileIdentity(c.rel)] = i + 1
	}
	return ranks
}

// positionalPicks fills every configured slot of a positional menu from the
// stable order. Auto's slot holds the anchor (the first file in that order).
// A tier, resolution or language row takes the first file that fits it, the
// anchor's file included, so its presence and its file never depend on which
// file Auto presents. An alternative takes the next file of the anchor's own
// quality, and a distinct row the next file of a quality not yet listed.
// Each file fills at most one row (resolution rows may repeat a file).
func (s *Service) positionalPicks(slots []versionSlot, pool []candidate, anchor core.Release, original string) []core.Release {
	out := make([]core.Release, len(slots))
	var picked []core.Release
	keys := map[string]bool{}
	anchorKey := ""
	if anchor.ID != "" {
		anchorKey = variantKey(anchor.Info)
		keys[anchorKey] = true
	}
	for i, slot := range slots {
		if slot.Kind == "auto" {
			out[i] = anchor
			continue
		}
		for _, c := range pool {
			r := c.rel
			if slot.Kind == "resolution" {
				if slot.matchesResolution(r.Info) {
					out[i] = r
					break
				}
				continue
			}
			if containsReleaseFile(picked, r) {
				continue
			}
			match := false
			switch slot.Kind {
			case "tier":
				match = r.Info.ResolutionTier() == core.ResolutionTier(0, slot.Height) && (slot.Source == "" || sourceClass(r.Info.Source) == slot.Source)
			case "alternative":
				match = anchorKey != "" && !sameReleaseFile(r, anchor) && variantKey(r.Info) == anchorKey
			case "distinct":
				match = anchor.ID != "" && !sameReleaseFile(r, anchor) && !keys[variantKey(r.Info)]
			case "language":
				match = languageCovered(s.releaseAudioLanguages(r, original), slot.Language)
			}
			if match {
				out[i] = r
				picked = append(picked, r)
				keys[variantKey(r.Info)] = true
				break
			}
		}
	}
	return out
}

// positionalMenuPicks is menuSlotPicks for a positional menu: a language slot
// no file covers is dropped and the plan rebuilt, as on any menu.
func (s *Service) positionalMenuPicks(profile core.QualityProfile, req core.ResolveRequest, limit int, langs []string, pool []candidate, anchor core.Release) ([]versionSlot, []core.Release) {
	original := titleOriginalLanguage(req.Title)
	if len(pool) == 0 {
		langs = slices.DeleteFunc(slices.Clone(langs), func(lang string) bool {
			return languageCovered([]string{original}, lang)
		})
	}
	for {
		slots := s.configuredSlots(profile, req.Client, limit, langs)
		picks := s.positionalPicks(slots, pool, anchor, original)
		removed := map[string]bool{}
		for i, slot := range slots {
			if slot.Kind == "language" && picks[i].ID == "" {
				removed[slot.Language] = true
			}
		}
		if len(removed) == 0 {
			return slots, picks
		}
		langs = slices.DeleteFunc(slices.Clone(langs), func(lang string) bool { return removed[lang] })
	}
}

// fixedPositionalSlot reports a configured row a positional menu always
// lists, filled or not: a named resolution tier. Every other row is listed
// only while a file fills it.
func fixedPositionalSlot(slot versionSlot) bool {
	return (slot.Kind == "tier" && slot.Ordinal == 0) || slot.Kind == "resolution"
}

func fixedPositionalRow(v core.ReleaseVariant) bool {
	if v.Auto {
		return false
	}
	slot, ok := parseVersionSlot(v.ID)
	return ok && fixedPositionalSlot(slot)
}

// positionalLayout puts a positional menu into its one layout: Auto, the
// fixed rows from the highest resolution down (configured order within a
// resolution), then every other row by its file's place in the stable order
// (rows the order does not know keep their relative order, after the ranked
// ones). Which fixed rows a menu lists depends on the configuration and the
// device only, so their order never moves a row either.
func positionalLayout(versions []core.ReleaseVariant, ranks map[string]int) []core.ReleaseVariant {
	if len(versions) == 0 {
		return versions
	}
	start := 0
	if versions[0].Auto {
		start = 1
	}
	var fixed, rest []core.ReleaseVariant
	for _, v := range versions[start:] {
		if fixedPositionalRow(v) {
			fixed = append(fixed, v)
		} else {
			rest = append(rest, v)
		}
	}
	slices.SortStableFunc(fixed, func(a, b core.ReleaseVariant) int {
		sa, _ := parseVersionSlot(a.ID)
		sb, _ := parseVersionSlot(b.ID)
		return cmp.Compare(sb.Height, sa.Height)
	})
	rank := func(v core.ReleaseVariant) int {
		if r, ok := ranks[stableFileIdentity(v.Release)]; ok {
			return r
		}
		return len(ranks) + 1
	}
	slices.SortStableFunc(rest, func(a, b core.ReleaseVariant) int { return cmp.Compare(rank(a), rank(b)) })
	out := make([]core.ReleaseVariant, 0, len(versions))
	out = append(out, versions[:start]...)
	out = append(out, fixed...)
	return append(out, rest...)
}

type probeCandidatesKey struct{}

// withProbeCandidates marks a version list built only to choose which files
// to probe ahead of play (WatchVersionSlots), never shown to a client. A
// positional menu then fills its rows from a search still in progress, so
// the files likely to fill them are probed while the slower indexers finish
// (#715). A probe is per file: a file that ends up behind no row costs one
// bounded probe and changes no list.
func withProbeCandidates(ctx context.Context) context.Context {
	return context.WithValue(ctx, probeCandidatesKey{}, true)
}

func probeCandidates(ctx context.Context) bool {
	on, _ := ctx.Value(probeCandidatesKey{}).(bool)
	return on
}
