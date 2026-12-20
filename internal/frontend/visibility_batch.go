package frontend

import (
	"context"
	"maps"
	"reflect"

	"github.com/braedonsaunders/ether/internal/core"
)

// VisibilityEvidencePreparer is a policy that can read visibility evidence
// for a batch of titles once, before they are checked one by one.
type VisibilityEvidencePreparer interface {
	PrepareVisibilityEvidence(context.Context, *core.User, []core.Title) context.Context
}

// LocalMovieReader resolves titles admitted through current local-library membership.
type LocalMovieReader interface {
	ReadLocalMovieTitles(context.Context, *core.Viewer, []core.RatingKey) (map[core.RatingKey]core.Title, error)
}

type localMovieAdmissionKey struct{}

// localMovieAdmissions holds a request's local movie admission, one entry
// per library scope: a screen of rows from several libraries reads each
// library's admission once.
type localMovieAdmissions []localMovieAdmission

type localMovieAdmission struct {
	viewer  *core.User
	scope   core.Filter
	scoped  bool
	checked map[core.RatingKey]bool
	titles  map[core.RatingKey]core.Title
}

func (a localMovieAdmission) covers(viewer *core.User, scope core.Filter, scoped bool) bool {
	return a.viewer == viewer && scoped == a.scoped && (!scoped || reflect.DeepEqual(scope, a.scope))
}

// LocalMovieAllowed checks the same file-backed admission as local detail.
func (v Visibility) LocalMovieAllowed(ctx context.Context, viewer *core.User, key core.RatingKey) bool {
	if v.LocalMovies == nil || key.Kind() != core.KindMovie {
		return false
	}
	_, ok := v.readLocalMovieAdmission(ctx, viewer, []core.RatingKey{key})[key]
	return ok
}

func (v Visibility) readLocalMovieAdmission(ctx context.Context, viewer *core.User, keys []core.RatingKey) map[core.RatingKey]core.Title {
	if v.LocalMovies == nil || viewer == nil || len(keys) == 0 {
		return nil
	}
	scope, scoped := core.LibraryVisibilityScope(ctx)
	batches, _ := ctx.Value(localMovieAdmissionKey{}).(localMovieAdmissions)
	for _, batch := range batches {
		if !batch.covers(viewer, scope, scoped) {
			continue
		}
		covered := true
		for _, key := range keys {
			if !batch.checked[key] {
				covered = false
				break
			}
		}
		if covered {
			return batch.titles
		}
	}
	local, err := v.LocalMovies(ctx, viewer, keys)
	if err != nil {
		return nil
	}
	return local
}

// PrepareLocalMovies reads local admission for titles once, under the
// library scope on ctx. Admission already read under other scopes stays on
// the returned context.
func (v Visibility) PrepareLocalMovies(ctx context.Context, viewer *core.User, titles []core.Title) context.Context {
	if v.LocalMovies == nil || viewer == nil || len(titles) == 0 {
		return ctx
	}
	scope, scoped := core.LibraryVisibilityScope(ctx)
	batches, _ := ctx.Value(localMovieAdmissionKey{}).(localMovieAdmissions)
	at := -1
	var prior localMovieAdmission
	for i, batch := range batches {
		if batch.covers(viewer, scope, scoped) {
			at, prior = i, batch
			break
		}
	}
	checked := make(map[core.RatingKey]bool, len(prior.checked)+len(titles))
	maps.Copy(checked, prior.checked)
	var keys []core.RatingKey
	for _, title := range titles {
		if title.Key.Kind() == core.KindMovie && !checked[title.Key] {
			checked[title.Key] = true
			keys = append(keys, title.Key)
		}
	}
	if len(keys) == 0 {
		return ctx
	}
	// A failed read admits none of these keys, as a failed point check does.
	local, _ := v.LocalMovies(ctx, viewer, keys)
	admitted := make(map[core.RatingKey]core.Title, len(prior.titles)+len(local))
	maps.Copy(admitted, prior.titles)
	maps.Copy(admitted, local)
	entry := localMovieAdmission{viewer: viewer, scope: scope, scoped: scoped, checked: checked, titles: admitted}
	next := make(localMovieAdmissions, 0, len(batches)+1)
	next = append(next, batches...)
	if at >= 0 {
		next[at] = entry
	} else {
		next = append(next, entry)
	}
	return context.WithValue(ctx, localMovieAdmissionKey{}, next)
}

// PrepareScopedLocalMovies reads local admission for titles a page shows
// under scope (one local library's rows) and keeps it on ctx without
// changing ctx's own scope.
func (v Visibility) PrepareScopedLocalMovies(ctx context.Context, viewer *core.User, scope core.Filter, titles []core.Title) context.Context {
	scoped := v.PrepareLocalMovies(core.WithLibraryVisibilityScope(ctx, scope), viewer, titles)
	if batches, ok := scoped.Value(localMovieAdmissionKey{}).(localMovieAdmissions); ok {
		return context.WithValue(ctx, localMovieAdmissionKey{}, batches)
	}
	return ctx
}

// PrepareTitles batches visibility evidence for point checks under one policy.
func (v Visibility) PrepareTitles(ctx context.Context, viewer *core.User, titles []core.Title) context.Context {
	if len(titles) == 0 {
		return ctx
	}
	ctx = v.PrepareLocalMovies(ctx, viewer, titles)
	if v.PrepareTitleScope != nil {
		ctx = v.PrepareTitleScope(ctx, viewer, titles)
	}
	if v.PrepareTitleChecks != nil {
		ctx = v.PrepareTitleChecks(ctx, viewer, titles)
	}
	if policy, ok := v.Policy.(VisibilityEvidencePreparer); ok {
		ctx = policy.PrepareVisibilityEvidence(ctx, viewer, titles)
	}
	return ctx
}

// VisibleTitles applies the same access rules as Visible, with discovery
// availability read once per distinct library scope in the candidate batch.
func (v Visibility) VisibleTitles(ctx context.Context, viewer *core.User, titles []core.Title) []core.Title {
	visible := v.VisibleTitleMask(ctx, viewer, titles)
	out := make([]core.Title, 0, len(titles))
	for i, title := range titles {
		if visible[i] {
			out = append(out, title)
		}
	}
	return out
}

// VisibleTitleMask keeps visibility aligned with the input, including repeated
// keys that have different title projections.
func (v Visibility) VisibleTitleMask(ctx context.Context, viewer *core.User, titles []core.Title) []bool {
	ctx = v.PrepareTitles(core.WithCatalogViewer(ctx, viewer), viewer, titles)
	type group struct {
		ctx    context.Context
		scope  core.Filter
		scoped bool
		titles []core.Title
		keys   map[core.RatingKey]int
		rows   []int
	}
	var groups []group
	visible := make([]bool, len(titles))
	rowContexts := make([]context.Context, len(titles))
	for i := range titles {
		title := &titles[i]
		if v.LocalMovieAllowed(ctx, viewer, title.Key) {
			visible[i] = true
			continue
		}
		rowCtx, ok := v.titleScope(ctx, viewer, title)
		if !ok || !TitleAllowedContext(rowCtx, v.Policy, viewer, title) {
			continue
		}
		scope, scoped := core.LibraryVisibilityScope(rowCtx)
		j := 0
		for ; j < len(groups); j++ {
			g := &groups[j]
			if g.scoped != scoped || scoped && !reflect.DeepEqual(g.scope, scope) {
				continue
			}
			// Availability results are keyed by title identity. Keep distinct
			// projections of that identity in separate batches, and reuse an
			// exact match without passing a duplicate to the availability source.
			if at, exists := g.keys[title.Key]; !exists || reflect.DeepEqual(g.titles[at], *title) {
				break
			}
		}
		if j == len(groups) {
			groups = append(groups, group{ctx: rowCtx, scope: scope, scoped: scoped, keys: make(map[core.RatingKey]int)})
		}
		g := &groups[j]
		if _, exists := g.keys[title.Key]; !exists {
			g.keys[title.Key] = len(g.titles)
			g.titles = append(g.titles, *title)
		}
		g.rows = append(g.rows, i)
		rowContexts[i] = rowCtx
	}
	for _, g := range groups {
		allowed := make(map[core.RatingKey]bool, len(g.titles))
		for _, title := range v.Available(g.ctx, viewer, g.titles) {
			allowed[title.Key] = true
		}
		for _, i := range g.rows {
			title := &titles[i]
			if allowed[title.Key] {
				visible[i], _ = v.parentAllowed(rowContexts[i], viewer, title)
			}
		}
	}
	return visible
}
