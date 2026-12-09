package collections

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

// A member missing from the index has no known content rating; a viewer
// with a rating limit must not see it (unknown ratings exceed every limit).
func TestFilterForUserHidesUnknownMembersFromRestrictedViewers(t *testing.T) {
	s := &Service{log: slog.Default(), now: time.Now}
	known, unknown := core.MovieKey(1), core.MovieKey(2)
	snap := &snapshot{entries: map[core.RatingKey]*entry{known: {key: known, crating: "PG"}}}
	keys := []core.RatingKey{known, unknown}
	kid := &core.User{ID: 2, MaxContentRating: "PG-13"}
	if got := s.filterForUser(context.Background(), keys, personalRules{}, kid, snap); len(got) != 1 || got[0] != known {
		t.Fatalf("restricted viewer sees %v, want only %v", got, known)
	}
	if got := s.filterForUser(context.Background(), keys, personalRules{}, &core.User{ID: 3}, snap); len(got) != 2 {
		t.Fatalf("unrestricted viewer sees %v", got)
	}
}

func TestPluginCollectionArtworkRequiresExactGrant(t *testing.T) {
	first, second := core.PluginKey(1), core.PluginKey(2)
	kind := core.PluginMediaType("community.books", "book")
	s := &Service{
		now: time.Now,
		librarySections: func(context.Context) map[int]core.MediaType {
			return map[int]core.MediaType{19: kind, 20: kind}
		},
		pluginMemberAccess: func(_ context.Context, _ *core.User, keys []core.RatingKey) (map[core.RatingKey]bool, error) {
			if len(keys) != 2 {
				t.Fatalf("expected a batched grant check, got %v", keys)
			}
			return map[core.RatingKey]bool{first: true}, nil
		},
	}
	snap := &snapshot{entries: map[core.RatingKey]*entry{
		first:  {key: first, libraryID: 19, contentKind: kind},
		second: {key: second, libraryID: 19, contentKind: kind},
	}}
	viewer := &core.User{ID: 2, AllowedLibraries: []core.LibraryID{20}}
	got := s.filterForUser(t.Context(), []core.RatingKey{first, second}, personalRules{}, viewer, snap)
	if len(got) != 1 || got[0] != first {
		t.Fatalf("poster candidates = %v, want %v", got, first)
	}
}

func TestCollectionPersonRuleWithIDRejectsNamesake(t *testing.T) {
	item := entry{cast: []int64{101}, castNamesLC: []string{"same name"}}
	if item.hasPerson(ref{ID: 102, Name: "Same Name", Role: "cast"}) || !item.hasPerson(ref{ID: 101, Name: "Same Name", Role: "cast"}) {
		t.Fatal("TMDB person ID must determine a match")
	}
}
