package subtitles

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/langtag"
)

// AutomaticPlayback is a detached, effective preference snapshot supplied by
// the authenticated session coordinator. SelectedAudio must be the language of
// the stream actually selected, never inferred from the title's language.
type AutomaticPlayback struct {
	Title                      *core.Title
	Viewer                     int64
	Playing, Manual            bool
	Languages, UnderstoodAudio []string
	SelectedAudio              string
	Preferences                Preferences
	Streams                    []core.StreamInfo
	Release                    string
}

// NeededAutomaticLanguages is conservative when playback or language evidence is
// unknown. Suitable text tracks cover their language without consuming quota.
func NeededAutomaticLanguages(p AutomaticPlayback) []string {
	if !p.Playing || p.Manual || p.Title == nil || p.Viewer <= 0 || p.Release == "" || len(p.Languages) == 0 {
		return nil
	}
	switch p.Preferences.Mode {
	case "always":
	case "foreign-only":
		if langtag.Normalize(p.SelectedAudio) == "" || len(p.UnderstoodAudio) == 0 {
			return nil
		}
		for _, lang := range p.UnderstoodAudio {
			if langtag.MatchTier(lang, p.SelectedAudio) > 0 {
				return nil
			}
		}
	default:
		return nil
	}
	if p.Preferences.Style == "forced" {
		return nil
	}
	var text []core.StreamInfo
	for _, stream := range p.Streams {
		if stream.Type != "subtitle" {
			continue
		}
		switch strings.ToLower(stream.Codec) {
		case "subrip", "srt", "ass", "ssa", "webvtt", "vtt", "mov_text", "text", "microdvd", "subviewer", "jacosub", "sami", "realtext", "stl", "ttml":
			text = append(text, stream)
		}
	}
	return missingForPreferences(&core.User{SubtitleLanguages: p.Languages}, text, p.Preferences)
}

// AutomaticTarget supplies the live session fence. Current must freshly check
// viewer authorization, effective rules, source revision and manual choices.
// Attach must atomically repeat those checks while publishing the actual track;
// a check-then-write implementation is not sufficient. The caller runs this
// worker off the timeline response, with the exact source's cancellation context.
type AutomaticTarget struct {
	Current func(context.Context) (AutomaticPlayback, error)
	Attach  func(context.Context, AutomaticPlayback, core.StreamInfo) error
}

var errAutomaticProviderPaused = errors.New("automatic subtitle provider paused")

// RunAutomatic handles one eligible playback attempt. It is intentionally not
// wired to Enrich: preparation and metadata must remain cache-only. The worker
// can attach tracks to the server session; clients may need to reopen playback.
func (s *Service) RunAutomatic(ctx context.Context, budget *AutomaticBudget, target AutomaticTarget) error {
	if s == nil || target.Current == nil || target.Attach == nil || !s.Enabled() {
		return nil
	}
	p, err := target.Current(ctx)
	if err != nil {
		return err
	}
	languages := NeededAutomaticLanguages(p)
	if len(languages) == 0 {
		s.log.Info("automatic subtitle skipped", "viewer", p.Viewer, "reason", "no_missing_preferred_language", "manual", p.Manual, "mode", p.Preferences.Mode)
		return nil
	}
	var attemptErr error
	for i, lang := range languages {
		if i > 0 {
			current, err := target.Current(ctx)
			if err != nil {
				return errors.Join(attemptErr, err)
			}
			if !sameAutomaticPlayback(p, current) {
				return errors.Join(attemptErr, core.ErrSourceChanged)
			}
			if !slices.Contains(NeededAutomaticLanguages(current), lang) {
				continue
			}
		}
		err := s.runAutomaticLanguage(ctx, budget, target, p, lang)
		attemptErr = errors.Join(attemptErr, err)
		if ctx.Err() != nil || errors.Is(err, core.ErrSourceChanged) || errors.Is(err, core.ErrUnauthorized) {
			break
		}
	}
	return attemptErr
}

func sameAutomaticPlayback(expected, current AutomaticPlayback) bool {
	return current.Viewer == expected.Viewer && current.Title != nil && current.Title.Key == expected.Title.Key &&
		current.Release == expected.Release && current.Preferences == expected.Preferences &&
		slices.Equal(current.Languages, expected.Languages)
}

func (s *Service) runAutomaticLanguage(ctx context.Context, budget *AutomaticBudget, target AutomaticTarget, p AutomaticPlayback, lang string) error {
	attach := func(st core.StreamInfo) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		return target.Attach(ctx, p, st)
	}
	// Only a source-compatible cache entry is automatically selected.
	hash, size := s.lookupVideoHash(p.Title, p.Release)
	cacheRelease := subtitleCacheRelease(p.Release, hash)
	sel, found := s.loadSelection(p.Title, lang, cacheRelease, p.Preferences)
	if !found && hash != "" {
		// Older automatic selections were indexed by release name alone.
		sel, found = s.loadSelection(p.Title, lang, p.Release, p.Preferences)
	}
	if found && selectionSatisfies(sel, p.Preferences) {
		return attach(sidecarStream(0, lang, sel))
	}
	attempt, ok, err := budget.Begin(ctx, p.Viewer, p.Title.Key, lang, s.now())
	if err != nil || !ok {
		s.log.Info("automatic subtitle", "viewer", p.Viewer, "key", p.Title.Key, "language", lang, "status", "reservation_or_backoff")
		return err
	}
	finish := func(status string) {
		// Context cancellation must not prevent recording an outcome. The spent
		// bit already persisted; this short write is diagnostic, never a refund.
		finishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), automaticStatusTimeout)
		defer cancel()
		_ = budget.Finish(finishCtx, attempt, status)
		s.log.Info("automatic subtitle", "viewer", p.Viewer, "key", p.Title.Key, "language", lang, "status", status)
	}
	ctx = context.WithValue(ctx, automaticHTTPKey{}, budget)
	candidates, err := s.searchProviders(ctx, p.Title, lang, p.Release, hash, size)
	if errors.Is(err, errAutomaticProviderPaused) {
		finish("paused")
		return nil
	}
	if err != nil {
		finish("error")
		return err
	}
	var chosen *Candidate
	release := releaseSig(p.Release)
	for _, c := range candidates {
		// Automatic choices require affirmative release compatibility. A high
		// popularity score alone must not spend quota on a different edition.
		if !c.HashMatch && releaseMatch(p.Release, c) < 2 && (release == "any" || releaseSig(c.Release) != release) {
			continue
		}
		if langtag.MatchTier(lang, c.Language) == 0 || !selectionSatisfies(selection{Forced: c.Forced, SDH: c.HearingImp}, p.Preferences) {
			continue
		}
		copy := c
		chosen = &copy
		break
	}
	if chosen == nil {
		finish("no_match")
		return nil
	}
	current, err := target.Current(ctx)
	if err != nil {
		finish("cancelled")
		return err
	}
	if !sameAutomaticPlayback(p, current) || !slices.Contains(NeededAutomaticLanguages(current), lang) {
		finish("cancelled")
		return core.ErrSourceChanged
	}
	id := cacheID(p.Title, lang, chosen.FileID)
	if !s.cached(id, "srt") || !s.cached(id, "vtt") {
		ok, err = budget.Spend(ctx, attempt, s.now(), chosen.ProviderID == "opensubtitles")
		if err != nil || !ok {
			finish("cancelled")
			return err
		}
		downloadCtx, err := s.pickPluginSubtitle(ctx, p.Title, *chosen)
		if err == nil {
			_, err = s.fetchAndCache(downloadCtx, id, *chosen, p.Title.Key)
		}
		if err != nil {
			if errors.Is(err, ErrQuota) {
				finish("quota")
			} else {
				finish("error")
			}
			return err
		}
	}
	sel = selection{ProviderTitle: chosen.Provider, ID: id, FileID: chosen.FileID, Language: lang, Release: chosen.Release, At: s.now().UTC(), Forced: chosen.Forced, SDH: chosen.HearingImp, Preference: prefSig(p.Preferences)}
	path := s.indexPath(p.Title, lang, cacheRelease, p.Preferences)
	if err = os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		finish("error")
		return err
	}
	raw, _ := json.Marshal(sel)
	s.pickMu.Lock()
	err = s.writeIndexFile(path, raw)
	s.pickMu.Unlock()
	if err != nil {
		finish("error")
		return err
	}
	if err = attach(sidecarStream(0, lang, sel)); err != nil {
		finish("cancelled")
		return err
	}
	finish("attached")
	return nil
}
