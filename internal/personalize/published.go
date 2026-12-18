package personalize

import (
	"bytes"
	"context"
	"encoding/gob"
	"fmt"
	"strconv"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend/kit/rowtext"
	"github.com/braedonsaunders/ether/internal/homepublish"
	"github.com/braedonsaunders/ether/internal/reqmemo"
	"github.com/braedonsaunders/ether/internal/store"
)

// Gob preserves internal core.Title and core.Hub fields omitted from their
// public JSON representations. Private personalize fields are mapped explicitly.
func mapOutput[A, B any](in []A, convert func(A) B) []B {
	if in == nil {
		return nil
	}
	out := make([]B, len(in))
	for i, value := range in {
		out[i] = convert(value)
	}
	return out
}

func mapOutputValues[K comparable, A, B any](in map[K]A, convert func(A) B) map[K]B {
	if in == nil {
		return nil
	}
	out := make(map[K]B, len(in))
	for key, value := range in {
		out[key] = convert(value)
	}
	return out
}

type outputItem struct {
	T      core.Title
	Base   float64
	Fit    float64
	Qual   float64
	Reason string
}

func encodeOutputItem(v candItem) outputItem {

	return outputItem{
		T:      v.t,
		Base:   v.base,
		Fit:    v.fit,
		Qual:   v.qual,
		Reason: v.reason,
	}
}
func decodeOutputItem(v outputItem) candItem {

	result := candItem{
		t:      v.T,
		base:   v.Base,
		fit:    v.Fit,
		qual:   v.Qual,
		reason: v.Reason,
	}

	return result
}

type outputCounts struct {
	History  int
	Language int
	Notable  int
}

func encodeOutputCounts(v filterCounts) outputCounts {

	return outputCounts{
		History:  v.history,
		Language: v.language,
		Notable:  v.notable,
	}
}
func decodeOutputCounts(v outputCounts) filterCounts {

	result := filterCounts{
		history:  v.History,
		language: v.Language,
		notable:  v.Notable,
	}

	return result
}

type outputFilters struct {
	Movie outputCounts
	Show  outputCounts
}

func encodeOutputFilters(v *rowFilterStats) *outputFilters {
	if v == nil {
		return nil
	}
	return &outputFilters{
		Movie: encodeOutputCounts(v.movie),
		Show:  encodeOutputCounts(v.show),
	}
}
func decodeOutputFilters(v *outputFilters) *rowFilterStats {
	if v == nil {
		return nil
	}
	result := &rowFilterStats{
		movie: decodeOutputCounts(v.Movie),
		show:  decodeOutputCounts(v.Show),
	}

	return result
}

type outputRow struct {
	TitleMessage  *rowtext.Message
	Kind          string
	Id            string
	Title         string
	Reason        string
	Context       string
	Source        string
	Items         []outputItem
	MinItems      int
	MaxItems      int
	KeepOrder     bool
	Scale         float64
	CollKey       core.RatingKey
	Typed         map[core.MediaType][]outputItem
	Relaxed       []outputItem
	RelaxedTyped  map[core.MediaType][]outputItem
	Hub           *core.Hub
	Scoped        *core.ScopedCollectionItems
	ColdHome      bool
	ColdOnly      bool
	Group         string
	SectionTitles map[core.MediaType]string
	Filtered      *outputFilters
}

func encodeOutputRow(v *candRow) *outputRow {
	if v == nil {
		return nil
	}
	return &outputRow{
		TitleMessage:  v.titleMessage,
		Kind:          v.kind,
		Id:            v.id,
		Title:         v.title,
		Reason:        v.reason,
		Context:       v.context,
		Source:        v.source,
		Items:         mapOutput(v.items, encodeOutputItem),
		MinItems:      v.minItems,
		MaxItems:      v.maxItems,
		KeepOrder:     v.keepOrder,
		Scale:         v.scale,
		CollKey:       v.collKey,
		Typed:         encodeTyped(v.typed),
		Relaxed:       mapOutput(v.relaxed, encodeOutputItem),
		RelaxedTyped:  encodeTyped(v.relaxedTyped),
		Hub:           v.hub,
		Scoped:        v.scoped,
		ColdHome:      v.coldHome,
		ColdOnly:      v.coldOnly,
		Group:         v.group,
		SectionTitles: v.sectionTitles,
		Filtered:      encodeOutputFilters(v.filtered),
	}
}
func decodeOutputRow(v *outputRow) *candRow {
	if v == nil {
		return nil
	}
	result := &candRow{
		titleMessage:  v.TitleMessage,
		kind:          v.Kind,
		id:            v.Id,
		title:         v.Title,
		reason:        v.Reason,
		context:       v.Context,
		source:        v.Source,
		items:         mapOutput(v.Items, decodeOutputItem),
		minItems:      v.MinItems,
		maxItems:      v.MaxItems,
		keepOrder:     v.KeepOrder,
		scale:         v.Scale,
		collKey:       v.CollKey,
		typed:         decodeTyped(v.Typed),
		relaxed:       mapOutput(v.Relaxed, decodeOutputItem),
		relaxedTyped:  decodeTyped(v.RelaxedTyped),
		hub:           v.Hub,
		scoped:        v.Scoped,
		coldHome:      v.ColdHome,
		coldOnly:      v.ColdOnly,
		group:         v.Group,
		sectionTitles: v.SectionTitles,
		filtered:      decodeOutputFilters(v.Filtered),
	}

	return result
}

type outputCrowd struct {
	Score     float32
	Consensus uint8
}

func encodeOutputCrowd(v crowdFeat) outputCrowd {

	return outputCrowd{
		Score:     v.score,
		Consensus: v.consensus,
	}
}
func decodeOutputCrowd(v outputCrowd) crowdFeat {

	result := crowdFeat{
		score:     v.Score,
		consensus: v.Consensus,
	}

	return result
}

type outputPerson struct {
	Name  string
	Role  string
	Thumb string
	Best  float64
}

func encodeOutputPerson(v personInfo) outputPerson {

	return outputPerson{
		Name:  v.name,
		Role:  v.role,
		Thumb: v.thumb,
		Best:  v.best,
	}
}
func decodeOutputPerson(v outputPerson) personInfo {

	result := personInfo{
		name:  v.Name,
		role:  v.Role,
		thumb: v.Thumb,
		best:  v.Best,
	}

	return result
}

func encodeTyped(in map[core.MediaType][]candItem) map[core.MediaType][]outputItem {
	return mapOutputValues(in, func(items []candItem) []outputItem { return mapOutput(items, encodeOutputItem) })
}

func decodeTyped(in map[core.MediaType][]outputItem) map[core.MediaType][]candItem {
	return mapOutputValues(in, func(items []outputItem) []candItem { return mapOutput(items, decodeOutputItem) })
}

type outputTaste struct {
	// Keep the exported affinities and explanation data.
	Taste                        *outputAffinities
	People                       map[int64]outputPerson
	GenreCorrections             map[string]float64
	PreferredLanguages           map[string]bool
	PlaybackByKey, EvidenceByKey map[core.RatingKey]*Evidence
}

func encodeTaste(ts *Taste) outputTaste {
	if ts == nil {
		return outputTaste{}
	}
	// People has a private value type, so encode it separately.
	public := encodeOutputAffinities(ts)
	return outputTaste{public, mapOutputValues(ts.People, encodeOutputPerson), ts.genreCorrections, ts.preferredLanguages, ts.playbackByKey, ts.evidenceByKey}
}

func (out outputTaste) restore() *Taste {
	ts := decodeOutputAffinities(out.Taste)
	if ts != nil {
		ts.People = mapOutputValues(out.People, decodeOutputPerson)
		ts.genreCorrections, ts.preferredLanguages = out.GenreCorrections, out.PreferredLanguages
		ts.playbackByKey, ts.evidenceByKey = out.PlaybackByKey, out.EvidenceByKey
	}
	return ts
}

type outputAffinities struct {
	UserID       int64
	BuiltAt      time.Time
	Confidence   float64
	Genre        map[string]float64
	Keyword      map[string]float64
	Person       map[int64]float64
	Decade       map[int]float64
	Language     map[string]float64
	Franchise    map[int64]float64
	Studio       map[string]float64
	Evidence     []Evidence
	Habits       core.TasteHabits
	DaypartGenre map[string]map[string]float64
	ContextGenre map[string]map[string]float64
	MovieShare   map[string]float64
	Overrides    []core.TasteOverride
}

func encodeOutputAffinities(v *Taste) *outputAffinities {
	if v == nil {
		return nil
	}
	return &outputAffinities{
		UserID:       v.UserID,
		BuiltAt:      v.BuiltAt,
		Confidence:   v.Confidence,
		Genre:        v.Genre,
		Keyword:      v.Keyword,
		Person:       v.Person,
		Decade:       v.Decade,
		Language:     v.Language,
		Franchise:    v.Franchise,
		Studio:       v.Studio,
		Evidence:     v.Evidence,
		Habits:       v.Habits,
		DaypartGenre: v.DaypartGenre,
		ContextGenre: v.ContextGenre,
		MovieShare:   v.MovieShare,
		Overrides:    v.Overrides,
	}
}
func decodeOutputAffinities(v *outputAffinities) *Taste {
	if v == nil {
		return nil
	}
	result := &Taste{
		UserID:       v.UserID,
		BuiltAt:      v.BuiltAt,
		Confidence:   v.Confidence,
		Genre:        v.Genre,
		Keyword:      v.Keyword,
		Person:       v.Person,
		Decade:       v.Decade,
		Language:     v.Language,
		Franchise:    v.Franchise,
		Studio:       v.Studio,
		Evidence:     v.Evidence,
		Habits:       v.Habits,
		DaypartGenre: v.DaypartGenre,
		ContextGenre: v.ContextGenre,
		MovieShare:   v.MovieShare,
		Overrides:    v.Overrides,
	}

	return result
}

type outputModel struct {
	LibrarySource        [2]uint64
	CatalogRulesRevision int64
	Generic              bool
	Taste                outputTaste
	Rows                 []*outputRow
	Fatigue              map[core.RatingKey]float64
	Crowd                map[core.RatingKey]outputCrowd
	Buzz                 map[core.RatingKey]float64
	BuiltAt              time.Time
	Took                 time.Duration
	PreferenceRevision   uint64
	PreferenceSignature  string
	Degraded             bool
}

func encodeOutputModel(v *userModel) *outputModel {
	if v == nil {
		return nil
	}
	return &outputModel{
		LibrarySource:        encodeLibrarySource(v.librarySource),
		CatalogRulesRevision: v.catalogRulesRevision,
		Generic:              v.generic,
		Taste:                encodeTaste(v.taste),
		Rows:                 mapOutput(v.rows, encodeOutputRow),
		Fatigue:              v.fatigue,
		Crowd:                mapOutputValues(v.crowd, encodeOutputCrowd),
		Buzz:                 v.buzz,
		BuiltAt:              v.builtAt,
		Took:                 v.took,
		PreferenceRevision:   v.preferenceRevision,
		PreferenceSignature:  v.preferenceSignature,
		Degraded:             v.degraded,
	}
}
func decodeOutputModel(v *outputModel) *userModel {
	if v == nil {
		return nil
	}
	result := &userModel{
		librarySource:        decodeLibrarySource(v.LibrarySource),
		catalogRulesRevision: v.CatalogRulesRevision,
		generic:              v.Generic,
		taste:                v.Taste.restore(),
		rows:                 mapOutput(v.Rows, decodeOutputRow),
		fatigue:              v.Fatigue,
		crowd:                mapOutputValues(v.Crowd, decodeOutputCrowd),
		buzz:                 v.Buzz,
		builtAt:              v.BuiltAt,
		took:                 v.Took,
		preferenceRevision:   v.PreferenceRevision,
		preferenceSignature:  v.PreferenceSignature,
		degraded:             v.Degraded,
	}

	return result
}

func encodeLibrarySource(src libraryCandidateSource) [2]uint64 {
	return [2]uint64{src.catalogue, src.availability}
}

func decodeLibrarySource(src [2]uint64) libraryCandidateSource {
	return libraryCandidateSource{catalogue: src[0], availability: src[1]}
}

func encodeOutput(value any) ([]byte, error) {
	var buffer bytes.Buffer
	err := gob.NewEncoder(&buffer).Encode(value)
	return buffer.Bytes(), err
}

func decodeOutput(encoded []byte, value any) error {
	return gob.NewDecoder(bytes.NewReader(encoded)).Decode(value)
}

const modelOutputKind = "recommendations-v1"

func modelOutputScope(id int64) string { return strconv.FormatInt(id, 10) }

func (e *Engine) loadPublishedModel(ctx context.Context, id int64) (*userModel, error) {
	if e.opts.DB == nil {
		return nil, nil
	}
	e.mu.Lock()
	previous := e.models[id]
	e.mu.Unlock()
	var known uint64
	if previous != nil {
		known = previous.version
	}
	var encoded []byte
	stamp, err := homepublish.Read(ctx, e.opts.DB, modelOutputKind, modelOutputScope(id), known, &encoded)
	if err != nil {
		return previous, err
	}
	if stamp.Revision == known || stamp.Revision == 0 {
		return previous, nil
	}
	var output outputModel
	if err := decodeOutput(encoded, &output); err != nil {
		return previous, err
	}
	model := decodeOutputModel(&output)
	model.version, model.publishedInputAt = stamp.Revision, stamp.At
	e.mu.Lock()
	if current := e.models[id]; current == nil || current.version < model.version {
		e.models[id] = model
		delete(e.pageModels, id)
		if id == genericID {
			clear(e.pageModels)
		}
	} else {
		model = current
	}
	e.mu.Unlock()
	return model, nil
}

func (e *Engine) readPublishedModel(ctx context.Context, id int64) {
	_, err := reqmemo.Do(ctx, fmt.Sprintf("personalize:published:%p:%d", e, id), func() (*userModel, error) {
		return e.loadPublishedModel(ctx, id)
	})
	if err != nil && ctx.Err() == nil {
		e.log.Debug("personalize: read published recommendations", "viewer", id, "err", err)
	}
}

func (e *Engine) loadPageModels(ctx context.Context, id int64) {
	if id > 0 {
		e.readPublishedModel(ctx, id)
	}
	e.readPublishedModel(ctx, genericID)
}

const statsOutputKind = "ranking-stats-v1"
const statsTTL = 10 * time.Minute

type outputArm struct{ Shows, Reward float64 }
type outputStats struct {
	Global map[string]outputArm
	Users  map[int64]map[string]outputArm
}

func (e *Engine) loadPublishedStats(ctx context.Context) (*statsSnapshot, error) {
	e.statsMu.Lock()
	snapshot := e.stats
	e.statsMu.Unlock()
	var known uint64
	if snapshot != nil {
		known = snapshot.revision
	}
	var output outputStats
	stamp, err := homepublish.Read(ctx, e.opts.DB, statsOutputKind, "", known, &output)
	if err != nil || stamp.Revision == 0 || stamp.Revision == known {
		return snapshot, err
	}
	decode := func(v outputArm) arm { return arm{shows: v.Shows, reward: v.Reward} }
	snapshot = &statsSnapshot{revision: stamp.Revision, at: stamp.At, global: mapOutputValues(output.Global, decode),
		users: mapOutputValues(output.Users, func(values map[string]outputArm) map[string]arm {
			return mapOutputValues(values, decode)
		})}
	e.statsMu.Lock()
	if e.stats == nil || e.stats.revision < snapshot.revision {
		e.stats = snapshot
	} else {
		snapshot = e.stats
	}
	e.statsMu.Unlock()
	return snapshot, nil
}

func (e *Engine) statsFor(ctx context.Context) *statsSnapshot {
	snapshot, _ := reqmemo.Do(ctx, fmt.Sprintf("personalize:ranking-stats:%p", e), func() (*statsSnapshot, error) {
		return e.loadPublishedStats(ctx)
	})
	if snapshot != nil && e.now().Sub(snapshot.at) < statsTTL {
		return snapshot
	}
	e.statsMu.Lock()
	if !e.statsLoading && !time.Now().Before(e.statsRefreshAt) {
		e.mu.Lock()
		if !e.closed {
			e.statsLoading = true
			e.work.Add()
			e.wg.Go(func() {
				defer e.work.Done()
				ctx, cancel := context.WithTimeout(store.WithBackgroundDB(e.ctx), e.opts.BuildTimeout)
				defer cancel()
				e.refreshPublishedStats(ctx)
				e.statsMu.Lock()
				e.statsLoading = false
				e.statsRefreshAt = time.Now().Add(modelRetryDelay)
				e.statsMu.Unlock()
			})
		}
		e.mu.Unlock()
	}
	e.statsMu.Unlock()
	if snapshot != nil {
		return snapshot
	}
	return &statsSnapshot{}
}

func (e *Engine) refreshPublishedStats(ctx context.Context) {
	unlock, acquired, err := store.TrySessionLock(ctx, e.opts.DB, "home-ranking-stats")
	if err != nil || !acquired {
		return
	}
	if unlock != nil {
		defer unlock()
	}
	previous, err := e.loadPublishedStats(ctx)
	if err != nil || previous != nil && e.now().Sub(previous.at) < statsTTL {
		return
	}
	snapshot, err := e.computeStats(ctx)
	if err != nil {
		e.log.Debug("personalize: row stats failed", "err", err)
		return
	}
	encode := func(v arm) outputArm { return outputArm{Shows: v.shows, Reward: v.reward} }
	output := outputStats{Global: mapOutputValues(snapshot.global, encode),
		Users: mapOutputValues(snapshot.users, func(values map[string]arm) map[string]outputArm {
			return mapOutputValues(values, encode)
		})}
	snapshot.revision, err = homepublish.Publish(ctx, e.opts.DB, statsOutputKind, "", snapshot.at, output)
	if err != nil {
		e.log.Debug("personalize: publish row stats", "err", err)
		return
	}
	e.statsMu.Lock()
	if e.stats == nil || e.stats.revision < snapshot.revision {
		e.stats = snapshot
	}
	e.statsMu.Unlock()
}
