package experience

import (
	"context"
	"testing"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend"
)

type receiptEvidenceKey struct{}
type receiptViewKey struct{}

type receiptEvidencePolicy struct {
	allowAllPolicy
	loads int
}

func (p *receiptEvidencePolicy) PrepareVisibilityEvidence(ctx context.Context, _ *core.User, titles []core.Title) context.Context {
	p.loads++
	covered := make(map[core.RatingKey]bool, len(titles))
	for _, title := range titles {
		covered[title.Key] = true
	}
	return context.WithValue(ctx, receiptEvidenceKey{}, covered)
}

func TestRowReceiptsShareFavoriteEvidenceAcrossViews(t *testing.T) {
	viewer := &core.User{ID: 2, AllowedLibraries: []core.LibraryID{1, 2}}
	movie, episode := core.MovieKey(1), core.EpisodeKey(2, 1, 1)
	evidence := &receiptEvidencePolicy{}
	policy := RowInteractionPolicy{
		Visibility: Visibility{Policy: evidence},
		GetScopeTitles: func(_ context.Context, keys []core.RatingKey) (map[core.RatingKey]core.Title, error) {
			titles := make(map[core.RatingKey]core.Title, len(keys))
			for _, key := range keys {
				titles[key] = core.Title{Key: key}
			}
			return titles, nil
		},
		ScopeLibrary: func(ctx context.Context, _ *core.User, view string) context.Context {
			return context.WithValue(ctx, receiptViewKey{}, view)
		},
		AllowTitles: func(ctx context.Context, _ *core.User, keys []core.RatingKey) map[core.RatingKey]bool {
			covered, _ := ctx.Value(receiptEvidenceKey{}).(map[core.RatingKey]bool)
			if len(covered) != 2 || !covered[movie] || !covered[episode] {
				t.Fatalf("view did not get title evidence for the whole page: %v", covered)
			}
			return map[core.RatingKey]bool{keys[0]: ctx.Value(receiptViewKey{}) == "1"}
		},
	}
	subject := func(view string, key core.RatingKey) ReceiptSubject {
		return ReceiptSubject{Impression: &core.NeutralImpression{
			Placement: string(frontend.PlacementLibrary), ViewID: view,
			Entries: []core.NeutralEntryRef{{Kind: string(frontend.RowEntryTitle), ID: key.String()}},
		}}
	}
	ctx := policy.PrepareBatch(t.Context(), viewer, []ReceiptSubject{subject("1", movie), subject("2", episode)})
	prefetch, _ := ctx.Value(rowInteractionPrefetchKey{}).(rowInteractionPrefetch)
	if evidence.loads > 1 || !prefetch.entryTitles["1"][movie] || prefetch.entryTitles["2"][episode] {
		t.Fatalf("evidence loads %d, per-view decisions %v", evidence.loads, prefetch.entryTitles)
	}
}
