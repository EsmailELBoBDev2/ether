package personalize

import (
	"errors"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

func samplePublication(viewerID int64, at time.Time, title string) *userModel {
	card := core.Title{
		Key: core.MovieKey(3), Title: title, Type: core.TypeMovie, LibraryID: 19,
		ThumbPath: "/wide.jpg", EnforcementRating: "PG",
		KindPresentation: &core.KindTitlePresentation{
			ViewerActions: &[]string{},
			DetailFacts:   &[]core.KindDetailFact{{Field: "edition", Label: "Edition", Value: "First"}},
		},
	}
	return &userModel{
		builtAt: at, publishedInputAt: at, taste: &Taste{UserID: viewerID, BuiltAt: at},
		rows: []*candRow{{id: "sample", items: []candItem{{t: card}}}},
	}
}

func TestPublicationInvalidatesAndReloadsOnAnotherNode(t *testing.T) {
	h := newHarness(t, nil)
	peer, err := New(h.e.opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(peer.Close)
	ctx := t.Context()
	const viewerID = 7
	for _, title := range []string{"Original", "Updated"} {
		prior := peer.RecommendationRevision(viewerID)
		revision, err := h.e.publishRecommendationModel(ctx, viewerID, samplePublication(viewerID, testNow, title), nil)
		if err != nil {
			t.Fatal(err)
		}
		if current := peer.RecommendationRevision(viewerID); current != revision || current <= prior {
			t.Fatalf("peer kept revision %d after publication %d (prior %d)", current, revision, prior)
		}
		model, err := peer.loadPublishedModel(ctx, viewerID)
		if err != nil || model == nil || model.version != revision || len(model.rows) != 1 {
			t.Fatalf("peer model did not reload: %+v, %v", model, err)
		}
		card := model.rows[0].items[0].t
		if card.Title != title || card.LibraryID != 19 || card.ThumbPath != "/wide.jpg" || card.EnforcementRating != "PG" ||
			card.KindPresentation == nil || card.KindPresentation.ViewerActions == nil ||
			card.KindPresentation.DetailFacts == nil || len(*card.KindPresentation.DetailFacts) != 1 || (*card.KindPresentation.DetailFacts)[0].Value != "First" {
			t.Fatalf("published title lost fields: %+v", card)
		}
	}
}

func TestDegradedEmptyModelKeepsGoodPublication(t *testing.T) {
	h := newHarness(t, nil)
	ctx := t.Context()
	const viewerID = 7
	good := samplePublication(viewerID, testNow, "Last good")
	revision, err := h.e.publishRecommendationModel(ctx, viewerID, good, nil)
	if err != nil {
		t.Fatal(err)
	}
	failed := &userModel{degraded: true, taste: &Taste{UserID: viewerID}, rows: []*candRow{{id: "empty"}}}
	if _, err := h.e.publishRecommendationModel(ctx, viewerID, failed, good); !errors.Is(err, core.ErrNotAvailable) {
		t.Fatalf("degraded publication error = %v", err)
	}
	if current := h.e.RecommendationRevision(viewerID); current != revision {
		t.Fatalf("failed build changed revision %d to %d", revision, current)
	}
	got, err := h.e.loadPublishedModel(ctx, viewerID)
	if err != nil || got == nil || got.rows[0].items[0].t.Title != "Last good" {
		t.Fatalf("last good publication missing: %+v, %v", got, err)
	}
}
