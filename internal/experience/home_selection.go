package experience

import (
	"context"
	"reflect"

	"github.com/braedonsaunders/ether/internal/core"
)

// HomeSelection obtains ranked shelves from the configured source. Policy-aware
// sources filter before ranking; finite custom sources are checked afterwards.
type HomeSelection struct {
	Source     core.Recommender
	Visibility Visibility
	Restricted bool
}

func (s HomeSelection) Rows(ctx context.Context, viewer *core.User, hc core.HubContext, typ core.MediaType, count int) ([]core.Hub, error) {
	ctx = core.WithCatalogViewer(ctx, viewer)
	if s.Source == nil {
		return nil, nil
	}
	var hubs []core.Hub
	var err error
	if source, ok := s.Source.(core.PolicyHomeCandidateSource); ok && s.Restricted {
		if typ == "" {
			hubs, err = source.HomeCandidatesWithPolicy(ctx, viewer, hc, count, s.Visibility.Visible)
		} else {
			allow := s.Visibility.Visible
			if s.Visibility.TitleScope == nil && s.Visibility.PrepareTitleScope == nil {
				ctx = core.WithCandidateTitlePreparation(ctx, s.prepareVisibility)
				allow = s.visibleFromBatch
			}
			hubs, err = source.SectionCandidatesWithPolicy(ctx, viewer, typ, hc, count, allow)
		}

		if err != nil {
			return nil, err
		}
	} else if typ == "" {
		if source, ok := s.Source.(core.HomeCandidateSource); ok {
			hubs, err = source.HomeCandidatesFor(ctx, viewer, hc, count)
		} else if source, ok := s.Source.(core.ContextualRecommender); ok {
			hubs, err = source.HomeHubsFor(ctx, viewer, hc, count)
		} else {
			hubs, err = s.Source.HomeHubs(ctx, viewer, count)
		}
	} else {
		if source, ok := s.Source.(core.SectionCandidateSource); ok {
			hubs, err = source.SectionCandidatesFor(ctx, viewer, typ, hc, count)
		} else if source, ok := s.Source.(core.ContextualRecommender); ok {
			hubs, err = source.SectionHubsFor(ctx, viewer, typ, hc, count)
		} else {
			hubs, err = s.Source.SectionHubs(ctx, viewer, typ, count)
		}
	}
	if err != nil || !s.Restricted {
		return hubs, err
	}
	return s.Filter(ctx, viewer, hubs), nil
}

type homeVisibilityKey struct{}

type homeVisibility struct {
	known   map[core.RatingKey]core.Title
	allowed map[core.RatingKey]bool
}

// prepareVisibility shares a single availability read for a section's pool.
// Inherited parent checks still run through the same playback policy.
func (s HomeSelection) prepareVisibility(ctx context.Context, viewer *core.User, pool []core.Title) context.Context {
	batch := homeVisibility{known: make(map[core.RatingKey]core.Title), allowed: make(map[core.RatingKey]bool)}
	var candidates []core.Title
	for _, title := range pool {
		if _, seen := batch.known[title.Key]; seen {
			continue
		}
		batch.known[title.Key] = title
		if s.Visibility.TitleAllowedContext(ctx, viewer, &title) {
			candidates = append(candidates, title)
		}
	}
	if len(candidates) > 0 {
		for _, title := range s.Visibility.Available(ctx, viewer, candidates) {
			batch.allowed[title.Key] = true
		}
	}
	return context.WithValue(ctx, homeVisibilityKey{}, batch)
}

func (s HomeSelection) visibleFromBatch(ctx context.Context, viewer *core.User, title *core.Title) bool {
	if batch, ok := ctx.Value(homeVisibilityKey{}).(homeVisibility); ok && title != nil {
		if known, found := batch.known[title.Key]; found && reflect.DeepEqual(known, *title) {
			return batch.allowed[title.Key] && s.Visibility.Playable(ctx, viewer, title)
		}
	}
	return s.Visibility.Visible(ctx, viewer, title)
}

func (s HomeSelection) Filter(ctx context.Context, viewer *core.User, hubs []core.Hub) []core.Hub {
	ctx = core.WithCatalogViewer(ctx, viewer)
	out := make([]core.Hub, len(hubs))
	copy(out, hubs)
	allow := s.Visibility.Visible
	if s.Visibility.TitleScope == nil && s.Visibility.PrepareTitleScope == nil {
		var titles []core.Title
		for _, h := range hubs {
			titles = append(titles, h.Items...)
		}
		ctx, allow = s.prepareVisibility(ctx, viewer, titles), s.visibleFromBatch
	}
	for i := range out {
		items := make([]core.Title, 0, len(out[i].Items))
		for _, item := range out[i].Items {
			if allow(ctx, viewer, &item) {
				items = append(items, item)
			}
		}
		out[i].Items = items
	}
	return out
}

// ArrangeHome selects original producer indices. Providers use their declared
// layout contract directly; rendering sidecars never enter a neutral layout.
func ArrangeHome(ctx context.Context, source core.Recommender, viewer *core.User, hc core.HubContext, section string, rows []core.Hub, candidates []core.NeutralHomeRow) ([]int, error) {
	if neutral, ok := source.(core.NeutralHomeLayoutSource); ok {
		situation := core.HomeSituation{Device: hc.Device, Daypart: hc.Daypart, Weekend: hc.Weekend, Now: hc.Now, LibraryID: hc.SectionID, Product: hc.Product, Platform: hc.Platform, SessionID: hc.SessionID, ClientID: hc.ClientID}
		return ArrangeNeutralHome(ctx, neutral, viewer, situation, section, candidates)
	}
	if layout, ok := source.(core.HomeLayoutSource); ok {
		input := make([]LayoutCandidate, len(rows))
		for i, row := range rows {
			input[i] = LayoutCandidate{ID: row.ID}
		}
		return ArrangeLayout(input, func([]LayoutCandidate) ([]string, error) {
			ordered, err := layout.FinalizeHome(ctx, viewer, hc, section, rows)
			if err != nil {
				return nil, err
			}
			ids := make([]string, len(ordered))
			for i, row := range ordered {
				ids[i] = row.ID
			}
			return ids, nil
		})
	}
	out := make([]int, len(rows))
	for i := range rows {
		out[i] = i
	}
	return out, nil
}
