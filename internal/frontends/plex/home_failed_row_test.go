package plex

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/frontend/kit/responseexpiry"
	"github.com/braedonsaunders/ether/internal/frontends/plex/model"
)

type brokenLiveHome struct{ liveHomeLineup }

func (*brokenLiveHome) LiveHomeShelves(context.Context, *frontend.Viewer, time.Time, int, ...string) (map[string]frontend.LiveHomeShelf, error) {
	return nil, errors.New("guide unavailable")
}

// Live now rows that cannot be read cost Home these rows and no others.
func TestBrokenLiveRowsLeaveTheRestOfHome(t *testing.T) {
	for _, target := range []string{"/hubs/promoted?count=12", "/hubs/promoted?count=12&contentDirectoryID=1,2"} {
		f := newFixture()
		want := decodeShelfContainer(t, f.get(t, target, jsonAccept...).Body.Bytes())
		f.srv.Close()
		f = newFixture()
		f.srv.setLiveTV(&brokenLiveHome{})
		f.srv.setTestSubscription(true)
		rec := f.get(t, target, jsonAccept...)
		if rec.Code != http.StatusOK {
			t.Errorf("%s: %d", target, rec.Code)
		} else if got := decodeShelfContainer(t, rec.Body.Bytes()); len(want.Hub) == 0 || len(got.Hub) != len(want.Hub) {
			t.Errorf("%s: %d rows, %d without Live TV", target, len(got.Hub), len(want.Hub))
		}
		f.srv.Close()
	}
}

type brokenVariantIDs struct {
	frontend.VariantIDs
	broken frontend.RatingKey
}

func (b brokenVariantIDs) ReadIDs(_ context.Context, refs []frontend.VariantRef) (map[frontend.VariantRef]int64, error) {
	if slices.ContainsFunc(refs, func(ref frontend.VariantRef) bool { return ref.Key == b.broken }) {
		return nil, errors.New("unreadable version")
	}
	return map[frontend.VariantRef]int64{}, nil
}

// A row that cannot be painted, for whatever reason, takes no other with it.
func TestOneBrokenRowLeavesTheOthers(t *testing.T) {
	f := newFixture()
	defer f.srv.Close()
	f.srv.variantIDs = &variantIDRegistry{shared: brokenVariantIDs{broken: core.MovieKey(2)}}
	page := func(id string, key int64) hubRender {
		return hubRender{paint: func(ctx context.Context) model.Hub {
			if key == 3 {
				panic("broken row")
			}
			slots := ctx.Value(hubTitlePageKey{}).(hubTitlePage).slots
			slots.refs = append(slots.refs, frontend.VariantRef{Key: core.MovieKey(key), ReleaseID: "a"})
			return model.Hub{HubIdentifier: id}
		}}
	}
	pr := &Request{User: &ownerUser}
	ctx, expiry := responseexpiry.Track(withRequest(t.Context(), pr), nil)
	ctx = context.WithValue(ctx, homePluginReadKey{}, &atomic.Bool{})
	var got []string
	for _, row := range f.srv.paintHomePages(ctx, pr, []hubRender{page("first", 1), page("version", 2), page("panic", 3), page("last", 4)}) {
		got = append(got, row.HubIdentifier)
	}
	if want := []string{"first", "", "", "last"}; !slices.Equal(got, want) {
		t.Errorf("rows %q, want %q", got, want)
	}
	if responseexpiry.Valid(expiry.Until(), time.Now()) {
		t.Error("a screen that lacks a row is kept")
	}
}
