package app

import (
	"context"
	"strconv"
	"strings"
	"sync"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/libraryfilter"
)

// Library season rules (Libraries › Rules, "Seasons" groups such as Hide
// specials) remove a show's matching seasons and their episodes from season
// and episode lists. Season lists carry no library context, so a library's
// season rules apply to every show in that library wherever it is opened; the
// built-in TV Shows library's apply to every show.

type seasonRuleSet struct {
	lib    core.Library
	filter *libraryfilter.Filter
}

type seasonRuleCache struct {
	mu   sync.Mutex
	gen  uint64
	ok   bool
	sets []seasonRuleSet
}

// seasonRuleSets returns the compiled season rules of every library that has
// any, recompiled when a library changes.
func (a *App) seasonRuleSets(ctx context.Context) []seasonRuleSet {
	if a == nil || a.libraries == nil {
		return nil
	}
	c := &a.seasonRules
	gen := a.libraries.Generation()
	c.mu.Lock()
	if c.ok && c.gen == gen {
		sets := c.sets
		c.mu.Unlock()
		return sets
	}
	defer c.mu.Unlock()
	libs, err := a.libraries.List(ctx)
	if err != nil {
		return nil
	}
	var sets []seasonRuleSet
	for _, lib := range libs {
		if !lib.SupportsSeasonRules() {
			continue
		}
		specs := libraryfilter.SeasonRuleSpecs(lib.Rules)
		if lib.ID != core.LibraryShows && !lib.ShowSpecials && len(specs) == 0 {
			continue
		}
		f, _ := libraryfilter.CompilePolicy(specs, "show")
		set := seasonRuleSet{lib: lib, filter: f}
		if lib.ID == core.LibraryShows {
			sets = append([]seasonRuleSet{set}, sets...)
		} else {
			sets = append(sets, set)
		}
	}
	c.gen, c.ok, c.sets = gen, true, sets
	return sets
}

// seasonHider evaluates explicit rules first. A matching Hide in any member
// library applies everywhere. An explicit Show overrides the specials default.
// For unscoped lists, specials are shown when any member library enables them.
func (a *App) seasonHider(ctx context.Context, sets []seasonRuleSet, show core.RatingKey) func(int, string, bool) bool {
	var showTitle *core.Title
	var applies []seasonRuleSet
	var loaded bool
	return func(number int, name string, canonicalSpecial bool) bool {
		name = defaultSeasonName(number, name)
		special := canonicalSpecial || number == 0 || strings.EqualFold(strings.TrimSpace(name), "Specials")
		if !loaded {
			loaded = true
			for _, set := range sets {
				lib := set.lib
				if lib.ID != core.LibraryShows {
					if showTitle == nil && a.catalog != nil {
						showTitle, _ = a.catalog.CachedGet(ctx, show)
						if showTitle == nil {
							break
						}
					}
					if !a.libProfiles.InLibrary(ctx, showTitle, lib.ID) {
						continue
					}
				}
				applies = append(applies, set)
			}
		}
		showSpecials := false
		for _, set := range applies {
			hidden, matched := set.filter.SeasonDecision(number, name)
			if hidden {
				return true
			}
			showSpecials = showSpecials || matched || set.lib.ShowSpecials
		}
		return special && !showSpecials
	}
}

// withoutHiddenSeasons drops seasons, and episodes of seasons, that a library
// season rule hides. Other titles pass through.
func (a *App) withoutHiddenSeasons(ctx context.Context, items []core.Title) []core.Title {
	if len(items) == 0 {
		return items
	}
	var sets []seasonRuleSet
	var initialized bool
	var hiders map[core.RatingKey]func(int, string, bool) bool
	out := items
	for i, item := range items {
		if item.Type != core.TypeSeason && item.Type != core.TypeEpisode {
			if len(out) != len(items) {
				out = append(out, item)
			}
			continue
		}
		if item.Key.IsPluginKey() || item.Key.IsLocalPersonalKey() {
			if len(out) != len(items) {
				out = append(out, item)
			}
			continue
		}
		if !initialized {
			sets = a.seasonRuleSets(ctx)
			if len(sets) == 0 {
				return items
			}
			initialized = true
		}
		show, name := item.ShowKey, item.SeasonTitle
		if item.Type == core.TypeSeason {
			name = item.Title
			if show == 0 {
				show = item.ParentKey
			}
		}
		key := item.Key
		if show == 0 && (key.Kind() == core.KindEpisode || key.Kind() == core.KindSeason) {
			show = core.ShowKey(key.TMDB())
		}
		hide := hiders[show]
		if hide == nil {
			if hiders == nil {
				hiders = make(map[core.RatingKey]func(int, string, bool) bool)
			}
			hide = a.seasonHider(ctx, sets, show)
			hiders[show] = hide
		}
		canonicalSpecial := key.Kind() == core.KindEpisode && key.Season() == 0
		if show != 0 && hide(item.Season, name, canonicalSpecial) {
			if len(out) == len(items) {
				out = append(items[:0:0], items[:i]...)
			}
		} else if len(out) != len(items) {
			out = append(out, item)
		}
	}
	return out
}

// defaultSeasonName is the name the catalogue gives a season without its own.
func defaultSeasonName(number int, name string) string {
	if name != "" {
		return name
	}
	if number == 0 {
		return "Specials"
	}
	return "Season " + strconv.Itoa(number)
}
