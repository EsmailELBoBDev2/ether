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
	Affinities         *outputAffinities
	GenreCorrections   map[string]float64
	PreferredLanguages map[string]bool
	EvidenceKinds      map[core.RatingKey]string
}

func encodeTaste(ts *Taste) outputTaste {
	if ts == nil {
		return outputTaste{}
	}
	// The Home ranker uses the evidence kind, not the historical titles.
	kinds := make(map[core.RatingKey]string, len(ts.evidenceByKey)+len(ts.playbackByKey))
	for key, evidence := range ts.evidenceByKey {
		kinds[key] = evidence.Kind
	}
	for key, evidence := range ts.playbackByKey {
		kinds[key] = evidence.Kind
	}
	return outputTaste{encodeOutputAffinities(ts), ts.genreCorrections, ts.preferredLanguages, kinds}
}

func (out outputTaste) restore() *Taste {
	ts := decodeOutputAffinities(out.Affinities)
	if ts != nil {
		ts.genreCorrections, ts.preferredLanguages = out.GenreCorrections, out.PreferredLanguages
		ts.evidenceByKey = make(map[core.RatingKey]*Evidence, len(out.EvidenceKinds))
		for key, kind := range out.EvidenceKinds {
			ts.evidenceByKey[key] = &Evidence{Key: key, Kind: kind}
		}
	}
	return ts
}

const tasteDetailOutputKind = "taste-detail-v1"

type outputTasteDetail struct {
	People                       map[int64]outputPerson
	Evidence                     []Evidence
	Overrides                    []core.TasteOverride
	PlaybackByKey, EvidenceByKey map[core.RatingKey]*Evidence
}

func (e *Engine) detailedTaste(ctx context.Context, m *userModel) *Taste {
	if m == nil || m.taste == nil {
		return nil
	}
	if m.tasteComplete || e.opts.DB == nil {
		return m.taste
	}
	var encoded []byte
	stamp, err := homepublish.Read(ctx, e.opts.DB, tasteDetailOutputKind, modelOutputScope(m.taste.UserID), 0, &encoded)
	if err != nil || stamp.Revision != m.version {
		return nil
	}
	var detail outputTasteDetail
	if err := decodeOutput(encoded, &detail); err != nil {
		return nil
	}
	full := *m.taste
	full.People = mapOutputValues(detail.People, decodeOutputPerson)
	full.Evidence, full.Overrides = detail.Evidence, detail.Overrides
	full.playbackByKey, full.evidenceByKey = detail.PlaybackByKey, detail.EvidenceByKey
	return &full
}

func (e *Engine) publishRecommendationModel(ctx context.Context, id int64, m *userModel) (uint64, error) {
	encoded, err := encodeOutput(encodeOutputModel(m))
	if err != nil {
		return 0, err
	}
	ts := m.taste
	detail, err := encodeOutput(outputTasteDetail{mapOutputValues(ts.People, encodeOutputPerson), ts.Evidence, ts.Overrides, ts.playbackByKey, ts.evidenceByKey})
	if err != nil {
		return 0, err
	}
	scope := modelOutputScope(id)
	return homepublish.PublishAll(ctx, e.opts.DB, m.publishedInputAt,
		homepublish.Artifact{Kind: modelOutputKind, Scope: scope, Value: encoded, ViewerID: max(0, id)},
		homepublish.Artifact{Kind: tasteDetailOutputKind, Scope: scope, Value: detail, ViewerID: max(0, id)})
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
	Habits       core.TasteHabits
	DaypartGenre map[string]map[string]float64
	ContextGenre map[string]map[string]float64
	MovieShare   map[string]float64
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
		Habits:       v.Habits,
		DaypartGenre: v.DaypartGenre,
		ContextGenre: v.ContextGenre,
		MovieShare:   v.MovieShare,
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
		Habits:       v.Habits,
		DaypartGenre: v.DaypartGenre,
		ContextGenre: v.ContextGenre,
		MovieShare:   v.MovieShare,
	}

	return result
}

type outputModel struct {
	WatchRevision        uint64
	LibraryRevision      uint64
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
		WatchRevision:        v.watchRevision,
		LibraryRevision:      v.libraryRevision,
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
		watchRevision:        v.WatchRevision,
		libraryRevision:      v.LibraryRevision,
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
	if stamp.Revision == 0 && previous != nil && !previous.publishedInputAt.IsZero() {
		e.mu.Lock()
		if e.models[id] == previous {
			delete(e.models, id)
			delete(e.pageModels, id)
		}
		replacement := e.models[id]
		e.mu.Unlock()
		return replacement, nil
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
	model.user.ID = id
	model.librarySource = e.libraryCandidateSource()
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
	revision, err := e.libraryInput(ctx)
	if err != nil {
		return
	}
	e.mu.Lock()
	viewer, shared := e.models[id], e.models[genericID]
	e.mu.Unlock()
	if viewer != nil && viewer.libraryRevision < revision {
		e.ensureModel(id)
	}
	if shared != nil && shared.libraryRevision < revision {
		e.ensureModel(genericID)
	}

}

const statsOutputKind = "ranking-stats-v1"
const statsTTL = 10 * time.Minute

type outputArm struct{ Shows, Reward float64 }

func (e *Engine) statsFor(ctx context.Context, viewerID int64) *statsSnapshot {
	snapshot, _ := reqmemo.Do(ctx, fmt.Sprintf("personalize:ranking-stats:%p:%d", e, viewerID), func() (*statsSnapshot, error) {
		var global, viewer map[string]outputArm
		stamp, err := homepublish.ReadWithScope(ctx, e.opts.DB, statsOutputKind, modelOutputScope(viewerID), &global, &viewer)
		if err != nil {
			return nil, err
		}
		decode := func(v outputArm) arm { return arm{shows: v.Shows, reward: v.Reward} }
		return &statsSnapshot{revision: stamp.Revision, at: stamp.At, global: mapOutputValues(global, decode),
			users: map[int64]map[string]arm{viewerID: mapOutputValues(viewer, decode)}}, nil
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
	if !e.statsBuildMu.TryLock() {
		return
	}
	defer e.statsBuildMu.Unlock()
	unlock, acquired, err := store.TrySessionLock(ctx, e.opts.DB, "home-ranking-stats")
	if err != nil || !acquired {
		return
	}
	if unlock != nil {
		defer unlock()
	}
	var previous map[string]outputArm
	stamp, err := homepublish.Read(ctx, e.opts.DB, statsOutputKind, "", 0, &previous)
	e.statsMu.Lock()
	forced := e.statsInvalidated
	e.statsMu.Unlock()
	if err != nil || stamp.Revision != 0 && e.now().Sub(stamp.At) < statsTTL && forced.IsZero() {
		return
	}
	snapshot, err := e.computeStats(ctx)
	if err != nil {
		e.log.Debug("personalize: row stats failed", "err", err)
		return
	}
	encode := func(v arm) outputArm { return outputArm{Shows: v.shows, Reward: v.reward} }
	artifacts := make([]homepublish.Artifact, 0, len(snapshot.users)+1)
	artifacts = append(artifacts, homepublish.Artifact{Kind: statsOutputKind, Value: mapOutputValues(snapshot.global, encode)})
	for id, stats := range snapshot.users {
		artifacts = append(artifacts, homepublish.Artifact{Kind: statsOutputKind, Scope: modelOutputScope(id),
			Value: mapOutputValues(stats, encode), ViewerID: id})
	}
	snapshot.revision, err = homepublish.ReplaceKind(ctx, e.opts.DB, statsOutputKind, snapshot.at, artifacts...)
	if err != nil {
		e.log.Debug("personalize: publish row stats", "err", err)
		return
	}
	e.statsMu.Lock()
	if e.statsInvalidated == forced {
		e.statsInvalidated = time.Time{}
	}
	e.statsMu.Unlock()
}

const ownerOutputKind = "owner-rows-v1"

type outputOwnerRows struct {
	Day       string
	NextRetry time.Time
	Partial   bool
	Rows      []core.CollectionRow
}

func (e *Engine) readPublishedOwner(ctx context.Context, key string, known uint64) (outputOwnerRows, homepublish.Stamp, error) {
	var encoded []byte
	var output outputOwnerRows
	stamp, err := homepublish.Read(ctx, e.opts.DB, ownerOutputKind, key, known, &encoded)
	if err == nil && stamp.Revision != 0 && stamp.Revision != known {
		err = decodeOutput(encoded, &output)
	}
	return output, stamp, err
}

// Caller holds e.mu.
func (e *Engine) installPublishedOwner(ent *ownerEntry, output outputOwnerRows, stamp homepublish.Stamp, goodPrefix string, placed []string, scopes map[string]core.CollectionRowScopes) {
	ent.published, ent.at, ent.rows, ent.partial = stamp.Revision, stamp.At, output.Rows, output.Partial
	ent.nextRetry = output.NextRetry
	for _, id := range placed {
		key := ownerRowSourceKey(goodPrefix+id, scopes[id].CacheKey)
		e.ownerGood[key] = ownerGoodEntry{gone: true, day: output.Day, nextRetry: ent.nextRetry}
	}
	for _, row := range output.Rows {
		key := ownerRowSourceKey(goodPrefix+row.CollectionID, scopes[row.CollectionID].CacheKey)
		e.ownerGood[key] = ownerGoodEntry{row: row, at: stamp.At, day: output.Day, nextRetry: ent.nextRetry, outcome: core.RowRefreshComplete}
	}
	e.ownerVer++
}

func (e *Engine) refreshOwnerPublication(key, durableKey, goodPrefix string, user *core.User, hc core.HubContext, ent *ownerEntry, placed []string, scopes map[string]core.CollectionRowScopes) {
	defer func() {
		e.mu.Lock()
		ent.loading = false
		if ent.nextRetry.IsZero() || !e.now().Before(ent.nextRetry) {
			ent.nextRetry = e.now().Add(ownerRowsRetryTTL)
		}
		close(ent.done)
		e.mu.Unlock()
	}()
	ctx, cancel := context.WithTimeout(store.WithBackgroundDB(e.ctx), e.opts.BuildTimeout)
	defer cancel()
	unlock, acquired, err := store.TrySessionLock(ctx, e.opts.DB, "home-owner:"+durableKey)
	if err != nil || !acquired {
		return
	}
	if unlock != nil {
		defer unlock()
	}
	e.mu.Lock()
	known := ent.published
	e.mu.Unlock()
	latest, stamp, err := e.readPublishedOwner(ctx, durableKey, known)
	if err != nil {
		return
	}
	e.mu.Lock()
	if e.owner[key] != ent {
		e.mu.Unlock()
		return
	}
	if stamp.Revision > ent.published && stamp.Revision != known {
		e.installPublishedOwner(ent, latest, stamp, goodPrefix, placed, scopes)
	}
	fresh := !ent.at.IsZero() && e.now().Before(ent.nextRetry)
	e.mu.Unlock()
	if fresh {
		return
	}

	e.fetchOwnerRows(key, goodPrefix, user, hc, ent, placed, scopes)
	e.mu.Lock()
	at, retry, partial, usable := ent.at, ent.nextRetry, ent.partial, e.owner[key] == ent
	var rows []core.CollectionRow
	for _, id := range placed {
		source := e.ownerGood[ownerRowSourceKey(goodPrefix+id, scopes[id].CacheKey)]
		if !source.gone && !source.at.IsZero() {
			rows = append(rows, source.row)
		}
	}
	e.mu.Unlock()
	if !usable || partial && len(rows) == 0 {
		return
	}
	output := outputOwnerRows{Day: hc.Now.Format("2006-01-02"), NextRetry: retry, Partial: partial, Rows: rows}
	encoded, err := encodeOutput(output)
	if err == nil {
		var revision uint64
		revision, err = homepublish.PublishAll(ctx, e.opts.DB, at, homepublish.Artifact{Kind: ownerOutputKind, Scope: durableKey, Value: encoded, ViewerID: user.ID})
		if err == nil {
			e.mu.Lock()
			ent.published = max(ent.published, revision)
			e.mu.Unlock()
		}
	}
	if err != nil && ctx.Err() == nil {
		e.log.Debug("personalize: publish owner rows", "err", err)
	}
}

func (e *Engine) libraryInput(ctx context.Context) (uint64, error) {
	if e.opts.DB == nil {
		return 0, nil
	}
	return reqmemo.Do(ctx, fmt.Sprintf("personalize:library-input:%p", e), func() (uint64, error) {
		return homepublish.LibraryRevision(ctx, e.opts.DB)
	})
}

// LibraryChanged is called after library writes. It schedules only locally
// used viewers; other viewers keep their last output until their next use.
func (e *Engine) LibraryChanged() {
	ctx, cancel := context.WithTimeout(store.WithBackgroundDB(e.ctx), e.opts.BuildTimeout)
	defer cancel()
	if err := homepublish.LibraryChanged(ctx, e.opts.DB); err != nil {
		if ctx.Err() == nil {
			e.log.Warn("personalize: record library change", "err", err)
		}
		return
	}
	e.mu.Lock()
	ids := make([]int64, 0, len(e.users))
	for id := range e.users {
		if id > 0 {
			ids = append(ids, id)
		}
	}
	sharedUsed := e.models[genericID] != nil || e.flights[genericID] != nil
	e.mu.Unlock()
	for _, id := range ids {
		// The worker checks the committed library revision before building.
		e.ensureModel(id)
	}
	if sharedUsed {
		e.ensureModel(genericID)
	}
}
