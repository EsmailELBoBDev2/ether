package personalize

import (
	"slices"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/collections"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

func TestTop10TodayStudioAndViewerPageShareChart(t *testing.T) {
	ctx := t.Context()
	db, err := store.OpenMemory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	var studio *collections.Service
	h := newHarness(t, func(opts *Options) {
		studio, err = collections.New(db, opts.Catalog, quietLogger(), collections.WithNow(func() time.Time { return testNow }))
		if err != nil {
			t.Fatal(err)
		}
		opts.Collections = studio
	})
	if err := h.e.InitializeEtherCollections(ctx); err != nil {
		t.Fatal(err)
	}
	<-h.e.request(genericID).done
	spec, err := studio.GetSpec(ctx, etherRowCollectionID(KindTop10Today))
	if err != nil {
		t.Fatal(err)
	}
	spec.ContentScope = []string{"movie"}
	spec.Sort, spec.SortDesc, spec.Limit = "rating", true, 5
	if _, err := studio.UpdateSpec(ctx, spec.ID, *spec); err != nil {
		t.Fatal(err)
	}
	preview, err := studio.Preview(ctx, *spec, 60)
	if err != nil {
		t.Fatal(err)
	}
	want := make([]core.RatingKey, 0, 5)
	for _, title := range preview.Items {
		if title.Type != core.TypeMovie {
			t.Fatalf("movie studio preview contains %s", title.Type)
		}
		want = append(want, title.Key)
	}
	if len(want) != 5 {
		t.Fatalf("studio preview = %v, want five movies", want)
	}
	viewer := &core.User{ID: 27}
	h.finish(viewer.ID, want[0], testNow.AddDate(0, 0, -2))
	if err := h.e.Rebuild(ctx, viewer); err != nil {
		t.Fatal(err)
	}
	page := libPage(core.LibraryMovies)
	mustSavePage(t, h.e, rpage(page, prow(KindTop10Today, core.PlacementPinned, 1)))
	hc := hubContext(testNow, core.DeviceTV)
	for _, user := range []*core.User{{}, viewer} {
		rows := h.e.home(ctx, user, hc, core.TypeMovie, 12, true).Rows
		var got []core.RatingKey
		for _, row := range rows {
			if row.Kind == KindTop10Today && !row.Hidden {
				for _, title := range row.Items {
					got = append(got, title.Key)
				}
			}
		}
		if !slices.Equal(got, want) {
			t.Fatalf("viewer %d got %v, studio showed %v", user.ID, got, want)
		}
	}
}
