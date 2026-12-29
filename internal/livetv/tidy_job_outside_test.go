package livetv

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestTidyCleanResumeOutside(t *testing.T) {
	for _, change := range []string{"delete_group", "drop_member", "restore_with_edits"} {
		t.Run(change, func(t *testing.T) {
			ctx := t.Context()
			s := testService(t, Options{})
			var list strings.Builder
			list.WriteString("#EXTM3U\n")
			for i := range 40 {
				fmt.Fprintf(&list, "#EXTINF:-1 tvg-id=\"id%d\" group-title=\"Bay\",--- Harbor %02d ---\nhttps://example.invalid/%d\n", i, i+1, i)
			}
			if _, err := s.ImportSource(ctx, Source{ID: "coast", Name: "Coast", Playlist: list.String()}); err != nil {
				t.Fatal(err)
			}
			cs, err := s.AllowedChannels(ctx, ownerUser())
			if err != nil || len(cs) != 40 {
				t.Fatalf("initial visible rows %d: %v", len(cs), err)
			}
			g := OwnerGroup{ID: "shore", Name: "Shore"}
			for _, c := range cs {
				g.Channels = append(g.Channels, c.ID)
			}
			if err := s.SaveOwnerGroups(ctx, []OwnerGroup{g}); err != nil {
				t.Fatal(err)
			}
			r := tidyRequest{Action: "clean", Groups: []tidyGroup{{OwnerGroupID: g.ID}}}
			if change == "restore_with_edits" {
				if got := applyGroupRule(t, s, r); got.Changed != 40 {
					t.Fatalf("cleaned %d headings", got.Changed)
				}
				r.Restore = true
			}
			r.Revision = tidyCall(t, s, "preview", r, 200).Revision
			q, cancel := context.WithCancel(ctx)
			defer cancel()
			q = context.WithValue(q, tidyWriterTiming{}, func(held bool) {
				if !held {
					cancel()
				}
			})
			got, err := s.tidyChannels(q, r, true)
			if err == nil || got.Changed != 32 {
				t.Fatalf("interruption after %d rows: %v", got.Changed, err)
			}
			policy, err := readTidyPolicy(ctx, s.o.DB)
			if err != nil || policy.Pending == nil || len(policy.Clean.Groups) > 0 != r.Restore {
				t.Fatalf("interrupted policy %+v: %v", policy, err)
			}
			// Pick an actually hidden row, independent of the writer's ordering.
			cs, err = s.Channels(ctx)
			if err != nil {
				t.Fatal(err)
			}
			var hidden []string
			for _, c := range cs {
				if tidyFlags(c).Heading {
					hidden = append(hidden, c.ID)
				}
			}
			wantHidden := 32
			if r.Restore {
				wantHidden = 8
			}
			if len(hidden) != wantHidden {
				t.Fatalf("interrupted with %d hidden, want %d", len(hidden), wantHidden)
			}
			id := hidden[0]
			switch change {
			case "delete_group":
				if err := s.SaveOwnerGroups(ctx, nil); err != nil {
					t.Fatal(err)
				}
			case "drop_member":
				i := slices.Index(g.Channels, id)
				g.Channels = slices.Delete(g.Channels, i, i+1)
				if err := s.SaveOwnerGroups(ctx, []OwnerGroup{g}); err != nil {
					t.Fatal(err)
				}
			case "restore_with_edits":
				var saved Channel
				if code := ownerJSON(t, s, "PATCH", "/channels/"+id, `{"name":"Harbor View","favorite":true}`, &saved); code != 200 {
					t.Fatalf("manual edit returned %d", code)
				}
			}
			if err := s.resumeTidy(ctx); err != nil {
				t.Fatal(err)
			}
			policy, err = readTidyPolicy(ctx, s.o.DB)
			if err != nil || policy.Pending != nil {
				t.Fatalf("unfinished policy %+v: %v", policy, err)
			}
			visible, err := s.AllowedChannels(ctx, ownerUser())
			if err != nil {
				t.Fatal(err)
			}
			if change == "drop_member" {
				if policy.Clean.All || !slices.Equal(policy.Clean.Groups, r.Groups) {
					t.Errorf("expected only the surviving group rule, got %+v", policy.Clean)
				}
				if len(visible) != 1 || visible[0].ID != id {
					t.Errorf("expected only dropped member %s visible, got %d rows", id, len(visible))
				}
			} else {
				if policy.Clean.All || len(policy.Clean.Groups) != 0 || len(policy.Clean.Except) != 0 {
					t.Errorf("unexpected Clean up rule %+v", policy.Clean)
				}
				if len(visible) != 40 {
					t.Errorf("only %d of 40 rows visible after resume", len(visible))
				}
			}
			c, err := s.Channel(ctx, id)
			if err != nil || tidyFlags(c).Heading {
				t.Errorf("heading still hidden on %s: %v", id, err)
			}
			if r.Restore && (c.Name != "Harbor View" || !c.Favorite) {
				t.Errorf("lost manual edits: name %q favorite %v", c.Name, c.Favorite)
			}
		})
	}
}

func TestTidyAfterCompletedGroupChange(t *testing.T) {
	ctx := t.Context()
	s := testService(t, Options{})
	if _, err := s.ImportSource(ctx, Source{ID: "bay", Name: "Bay", Playlist: m3uFixture("a=--- Harbor ---", "b=UK| Willow HD")}); err != nil {
		t.Fatal(err)
	}
	rows, err := s.Channels(ctx)
	if err != nil || len(rows) != 2 {
		t.Fatal(len(rows), err)
	}
	first, second := rows[0], rows[1]
	if first.GuideID != "a" {
		first, second = second, first
	}
	g := OwnerGroup{ID: "shore", Name: "Shore", Channels: []string{first.ID}}
	if err = s.SaveOwnerGroups(ctx, []OwnerGroup{g}); err != nil {
		t.Fatal(err)
	}
	applyGroupRule(t, s, tidyRequest{Action: "clean", Groups: []tidyGroup{{OwnerGroupID: g.ID}}})
	g.Channels = []string{second.ID}
	if err = s.SaveOwnerGroups(ctx, []OwnerGroup{g}); err != nil {
		t.Fatal(err)
	}
	if err = s.resumeTidy(ctx); err != nil {
		t.Fatal(err)
	}
	if c, err := s.Channel(ctx, first.ID); err != nil || tidyFlags(c).Heading {
		t.Errorf("former member still hidden %v", err)
	}
	if c, err := s.Channel(ctx, second.ID); err != nil || c.Name != "Willow" {
		t.Errorf("new member %q %v", c.Name, err)
	}
	if err = s.SaveOwnerGroups(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if err = s.resumeTidy(ctx); err != nil {
		t.Fatal(err)
	}
	if p, err := readTidyPolicy(ctx, s.o.DB); err != nil || len(p.Clean.Groups) > 0 || p.Pending != nil {
		t.Errorf("rule for deleted group %+v %v", p, err)
	}
	if c, err := s.Channel(ctx, second.ID); err != nil || c.Name != second.Name {
		t.Errorf("removed group %q %v", c.Name, err)
	}
}
