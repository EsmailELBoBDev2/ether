package quality

import (
	"cmp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/extend"
	"github.com/braedonsaunders/ether/internal/frontend/kit/rowtext"
	"github.com/braedonsaunders/ether/internal/releaseparse"
)

// OrderedVersionMenu returns the display order without changing the resolver's
// candidate priority. Callers with positional playback must issue this order.
func OrderedVersionMenu(versions []core.ReleaseVariant) []core.ReleaseVariant {
	if len(versions) < 2 {
		return versions
	}
	order := VersionMenuOrder(versions)
	out := make([]core.ReleaseVariant, len(versions))
	for n, at := range order {
		out[n] = versions[at]
	}
	return out
}

// VersionMenuOrder keeps the original indices available for prefetched facts.
func VersionMenuOrder(versions []core.ReleaseVariant) []int {
	type entry struct {
		index, height, priority int
	}
	entries := make([]entry, len(versions))
	for n, v := range versions {
		priority := 2
		if VersionReady(v) {
			priority = 1
		} else if core.IsAlternativeVersionSlot(v.ID) {
			priority = 3
		}
		height := versionMenuHeight(v)
		switch {
		case v.Auto:
			height, priority = 0, 0
		case v.ID == core.MoreVersionsSelector:
			height = -1
		}
		entries[n] = entry{n, height, priority}
	}
	slices.SortStableFunc(entries, func(a, b entry) int {
		if a.priority == 0 || b.priority == 0 {
			return cmp.Compare(a.priority, b.priority)
		}
		if a.height != b.height {
			return cmp.Compare(b.height, a.height)
		}
		return cmp.Compare(a.priority, b.priority)
	})
	order := make([]int, len(entries))
	for n, entry := range entries {
		order[n] = entry.index
	}
	return order
}

func VersionReady(v core.ReleaseVariant) bool {
	return v.Availability == core.VersionInstant || v.Availability == core.VersionCached
}

func versionMenuHeight(v core.ReleaseVariant) int {
	if video := v.Info.Video(); video != nil && (video.Width > 0 || video.Height > 0) {
		return core.ResolutionTier(video.Width, video.Height)
	}
	return v.Release.Info.ResolutionTier()
}

// CompactVersionMenuLabel uses the resolution supplied by a client's picker
// suffix when present. The suffix also distinguishes otherwise identical rows.
func CompactVersionMenuLabel(v core.ReleaseVariant, language, resolutionSuffix string, used map[string]bool) string {
	locale := rowtext.Locale(language)
	word := func(source string) string {
		return (&rowtext.Message{Source: source}).Render(locale, source)
	}
	if v.ID == core.MoreVersionsSelector {
		return MoreVersionsLabel(locale)
	}
	if v.ID == core.VersionCopySelector {
		return VariantLabel(v)
	}
	info := v.Release.Info
	placeholder := v.Release.ID == "" || strings.HasPrefix(v.Release.ID, core.VersionSelectorPrefix)
	var parts []string
	if v.Auto {
		parts = append(parts, word(extend.T("Auto").Source))
	}
	if resolutionSuffix == "" {
		if h := versionMenuHeight(v); h > 0 {
			parts = append(parts, core.ResolutionLabel(0, h))
		}
	}
	if v.MenuEdition != "" {
		parts = append(parts, v.MenuEdition)
	}
	if lang := core.VersionSlotLanguage(v.ID); lang != "" {
		if name := releaseparse.LanguageDisplayName(lang); name != "" {
			parts = append(parts, name)
		}
	}
	if layout := StereoLayout(v.Release, v.Info); layout != "" {
		parts = append(parts, layout)
	}

	// Leave room for a short ordinal if two copies have identical facts.
	const budget = 28
	add := func(part string) {
		if part != "" && (len(parts) == 0 || utf8.RuneCountInString(strings.Join(parts, " · "))+3+utf8.RuneCountInString(part) <= budget) {
			parts = append(parts, part)
		}
	}
	source := core.SourceLabel(info.Source)
	if placeholder && !v.Auto {
		// Cold source slots carry the target in their label and publish
		// no source facts until a concrete release fills the slot.
		if head, _, _ := strings.Cut(v.Label, " · "); strings.Contains(head, " ") {
			_, source, _ = strings.Cut(head, " ")
		}
	}
	if placeholder && v.Auto {
		source = ""
	}
	switch source {
	case "Blu-ray":
		source = "BluRay"
	case "WEB-DL", "WEBRip":
		source = "WEB"
	case "UHD":
		source = ""
	}
	add(source)
	if !placeholder {
		add(VersionAudioLabel(info))
		if size := VersionPayloadSize(v.Release.Size, v.Info); size > 0 && !v.Auto {
			gb := strconv.FormatFloat(float64(size)/(1<<30), 'f', 1, 64)
			format := extend.T("{size} GB").Source
			add(rowtext.Template(format, "size", gb).Render(locale, strings.ReplaceAll(format, "{size}", gb)))
		}
	}
	alt := core.IsAlternativeVersionSlot(v.ID)
	if alt && (placeholder || source == "" && VersionAudioLabel(info) == "") {
		add(word(extend.T("Alt").Source))
	}
	if VersionReady(v) && !v.Auto {
		add(word(extend.T("Ready").Source))
	} else if v.Availability == core.VersionFetch && !placeholder {
		add(word(extend.T("Needs download").Source))
	}
	if len(parts) == 0 {
		parts = append(parts, word(extend.T("Version").Source))
	}

	label := strings.Join(parts, " · ")
	key := func(label string) string { return resolutionSuffix + "\x00" + label }
	for n := 2; used[key(label)]; n++ {
		suffix := " · " + strconv.Itoa(n)
		for len(parts) > 1 && utf8.RuneCountInString(strings.Join(parts, " · ")+suffix) > budget {
			parts = parts[:len(parts)-1]
		}
		label = strings.Join(parts, " · ") + suffix
	}
	used[key(label)] = true
	return label
}
