package livetv

import "testing"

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

	if c, err := s.DisplayChannel(ctx, first.ID); err != nil || tidyFlags(c).Heading {
		t.Errorf("former member still hidden %v", err)
	}
	if c, err := s.DisplayChannel(ctx, second.ID); err != nil || c.Name != "Willow" {
		t.Errorf("new member %q %v", c.Name, err)
	}
	if err = s.SaveOwnerGroups(ctx, nil); err != nil {
		t.Fatal(err)
	}

	if c, err := s.DisplayChannel(ctx, second.ID); err != nil || c.Name != second.Name {
		t.Errorf("removed group %q %v", c.Name, err)
	}
}
