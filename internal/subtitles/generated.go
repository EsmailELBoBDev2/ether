package subtitles

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/langtag"
)

// StoreText saves subtitle text the server produced (a translation or a
// transcript) and remembers it as the viewer's pick for that language.
// A later call with the same title, language and file ID returns the cached
// track and does not rewrite it. It never contacts a provider.
func (s *Service) StoreText(title *core.Title, lang, label, text string, fileID int64) (core.StreamInfo, error) {
	st, err := s.CacheGeneratedText(title, lang, label, text, fileID)
	if err != nil {
		return core.StreamInfo{}, err
	}
	lang = st.Language
	sel := selection{ID: cacheID(title, lang, fileID), FileID: fileID, Language: lang, Release: label, At: s.now().UTC()}
	p := s.manualPath(title.Key, lang)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return core.StreamInfo{}, err
	}
	b, err := json.Marshal(sel)
	if err != nil {
		return core.StreamInfo{}, err
	}
	s.pickMu.Lock()
	err = s.writeIndexFile(p, b)
	s.pickMu.Unlock()
	return st, err
}

// GeneratedText looks up a generated track by its exact language and cache ID.
func (s *Service) GeneratedText(title *core.Title, lang, label string, fileID int64) (core.StreamInfo, bool) {
	if s == nil || title == nil || s.dir == "" || lang == "" {
		return core.StreamInfo{}, false
	}
	id := cacheID(title, lang, fileID)
	if !s.cached(id, "srt") || !s.cached(id, "vtt") {
		return core.StreamInfo{}, false
	}
	return generatedStream(id, lang, label), true
}

// CacheGeneratedText writes both formats without changing any viewer's selection.
func (s *Service) CacheGeneratedText(title *core.Title, lang, label, text string, fileID int64) (core.StreamInfo, error) {
	if title == nil || s == nil || s.dir == "" {
		return core.StreamInfo{}, fmt.Errorf("subtitle cache unavailable")
	}
	lang = langtag.Normalize(lang)
	if lang == "" {
		return core.StreamInfo{}, fmt.Errorf("subtitle language is required")
	}
	if fileID == 0 {
		return core.StreamInfo{}, fmt.Errorf("subtitle file id is required")
	}
	id := cacheID(title, lang, fileID)
	if !(s.cached(id, "srt") && s.cached(id, "vtt")) {
		srt, vtt, err := NormalizeLang([]byte(text), lang)
		if err != nil {
			return core.StreamInfo{}, err
		}
		if err := os.MkdirAll(s.dir, 0o755); err != nil {
			return core.StreamInfo{}, err
		}
		meta, _ := json.Marshal(map[string]any{
			"titleKey": title.Key.String(), "fileId": fileID, "language": lang,
			"release": label, "fetchedAt": s.now().UTC(), "generated": true,
		})
		for _, w := range []struct{ name, data string }{
			{id + ".json", string(meta)},
			{id + ".vtt", vtt},
			{id + ".srt", srt},
		} {
			if err := writeFileAtomic(filepath.Join(s.dir, w.name), []byte(w.data)); err != nil {
				return core.StreamInfo{}, err
			}
		}
	}
	return generatedStream(id, lang, label), nil
}

func generatedStream(id, lang, label string) core.StreamInfo {
	return core.StreamInfo{Type: "subtitle", Codec: "srt", Language: lang, Title: label, External: true, ExternalURL: URLPrefix + id}
}

// StreamByFileID returns a generated or picked sidecar already on disk.
// It does not download anything.
func (s *Service) StreamByFileID(title *core.Title, fileID int64) (core.StreamInfo, bool) {
	if s == nil || title == nil || s.dir == "" || fileID == 0 {
		return core.StreamInfo{}, false
	}
	for _, e := range s.titleSelections(title.Key) {
		if e.sel.FileID == fileID {
			return sidecarStream(0, e.sel.languageOr(e.lang), e.sel), true
		}
	}
	return core.StreamInfo{}, false
}

// SourceText selects a full cached subtitle and reads its effective cues.
func (s *Service) SourceText(key core.RatingKey, except string) (lang, text string, ok bool) {
	return s.SourceTextForRelease(context.Background(), key, except, "")
}

func (s *Service) SourceTextForRelease(ctx context.Context, key core.RatingKey, except, source string) (lang, text string, ok bool) {
	if s == nil || s.dir == "" {
		return "", "", false
	}
	var candidates []TranslationCandidate
	for _, e := range s.titleSelections(key) {
		st := sidecarStream(0, e.sel.languageOr(e.lang), e.sel)
		candidates = append(candidates, TranslationCandidate{Stream: st, Read: func(context.Context) string {
			return s.EffectiveSourceText(st.ExternalURL, source)
		}})
	}
	return SelectTranslationSource(ctx, candidates, except, "")
}

// EffectiveSourceText reads a cached sidecar using the playback timing rules.
func (s *Service) EffectiveSourceText(url, source string) string {
	id, ok := strings.CutPrefix(url, URLPrefix)
	if !ok || len(id) != 20 || strings.Trim(id, "0123456789abcdef") != "" {
		return ""
	}
	return s.readEffectiveSourceText(id, source)
}

func (s *Service) readEffectiveSourceText(id, source string) string {
	const max = 2 << 20
	path := filepath.Join(s.dir, id+".srt")
	st, err := os.Stat(path)
	if err != nil || st.Size() > max {
		return ""
	}
	r, _, err := s.OpenFormatAtStart(id, "srt", source)
	if err != nil {
		return ""
	}
	defer r.Close()
	b, err := io.ReadAll(io.LimitReader(r, max+1))
	if err != nil || len(b) > max {
		return ""
	}
	return string(b)
}

// ManualSidecars lists viewer-picked and uploaded tracks already on disk,
// including translations and transcriptions. No provider is required.
func (s *Service) ManualSidecars(title *core.Title, embedded []core.StreamInfo) []core.StreamInfo {
	if s == nil || title == nil || s.dir == "" {
		return nil
	}
	out, _ := mergeSidecars(context.Background(), nil, embedded, nil, s.readTitleSelections(title.Key, true), Preferences{}, nil)
	return out
}

// CachedSourceText reads original cue timings from a local sidecar. It never
// fetches an add-on URL or uses a correction made for another release.
func (s *Service) CachedSourceText(url string) []byte {
	id, ok := strings.CutPrefix(url, URLPrefix)
	if !ok || len(id) != 20 || strings.Trim(id, "0123456789abcdef") != "" {
		return nil
	}
	path := filepath.Join(s.dir, id+".srt")
	st, err := os.Stat(path)
	if err != nil || st.Size() > 2<<20 {
		return nil
	}
	b, _ := os.ReadFile(path)
	return b
}
