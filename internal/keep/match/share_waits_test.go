package match

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/cluster"
	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/debrid"
	"github.com/braedonsaunders/ether/internal/keep"
	"github.com/braedonsaunders/ether/internal/keep/runner"
)

// shareRun runs one runner walk over j and returns the stored job and its
// share-wait count. A second title ends the walk.
func shareRun(t *testing.T, s *Sources, j keep.Job) (keep.Job, int) {
	t.Helper()
	ctx := t.Context()
	got := must(s.Store.Job(ctx, j.ID))
	got.RetryAt, got.WaitUntil = time.Time{}, time.Time{}
	check(t, func() error { _, err := s.Store.UpdateJob(ctx, got); return err }())
	walk, stop := context.WithCancel(ctx)
	defer stop()
	s.Title = func(_ context.Context, key core.RatingKey) (*core.Title, error) {
		if key != episode.Key {
			stop()
			return nil, context.Canceled
		}
		return &episode, nil
	}
	c := cluster.NewSolo(cluster.Local{Roles: config.NodeRoles{config.RoleServer}, Identity: cluster.Identity{NodeID: "node"}}, nil)
	runner.Runner{Store: s.Store, Cluster: c, NewPass: s.NewPass}.Run(walk)
	got = must(s.Store.Job(ctx, j.ID))
	var r Resume
	if got.ResumeRelease != "" {
		check(t, json.Unmarshal([]byte(got.ResumeRelease), &r))
	}
	return got, r.ShareWaits
}

func shareGap() error {
	return &core.KeepGapError{Until: time.Now().Add(time.Hour), Share: true, Err: core.ErrSourceUnavailable}
}

// Every pass that waits for a spent share counts, whatever cursor it
// keeps; every complete search ends the count, whatever its verdict.
func TestShareWaitsCount(t *testing.T) {
	type pass struct {
		search func([]core.Release) ([]core.Release, error)
		waits  int
		cursor bool // the saved cursor must survive this pass
	}
	many := make([]core.Release, maxCandidates+2)
	for i := range many {
		r := pack
		r.ID = fmt.Sprint(i)
		r.InfoHash = fmt.Sprintf("%040x", i+1)
		many[i] = r
	}
	all := func(rs []core.Release) ([]core.Release, error) { return rs, nil }
	shareLosingFirst := func(rs []core.Release) ([]core.Release, error) { return rs[1:], shareGap() }
	for _, tc := range []struct {
		name    string
		rows    []core.Release
		picked  bool
		missing bool // the vault cannot read back a matched copy
		held    bool
		failing bool // the candidate past the cursor is held but unreadable
		passes  []pass
	}{
		// A share-limited search that changes the candidates before the
		// saved cursor resets nothing, so it must still count.
		{name: "cursor", rows: many, passes: []pass{{all, 0, false}, {shareLosingFirst, 1, false}, {shareLosingFirst, 2, false}}},
		// A complete search that fails a read past the saved cursor clears
		// the count but keeps the cursor.
		{name: "cursor then failed read", rows: many, failing: true, passes: []pass{{all, 0, true}, {shareLosingFirst, 1, true}, {all, 0, true}}},
		// A complete search that ends in Retry or Downloading clears the count.
		{name: "missing payload", rows: []core.Release{pack}, held: true, missing: true, passes: []pass{
			{func(rs []core.Release) ([]core.Release, error) { return rs, shareGap() }, 1, false}, {all, 0, false}}},
		// A pick whose complete search no longer lists it clears the count.
		{name: "picked", rows: []core.Release{pack}, picked: true, passes: []pass{
			{func(rs []core.Release) ([]core.Release, error) { return rs, shareGap() }, 1, false},
			{func([]core.Release) ([]core.Release, error) { return nil, nil }, 0, false}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, j := fixture(t)
			must(s.Store.AddJob(t.Context(), keep.Job{KeepID: must(s.Store.Add(t.Context(), keep.Keep{TitleKey: core.EpisodeKey(2, 1, 3), Profile: "HD"}, keep.Reason{Reason: "owner"})).ID, Kind: keep.JobAdd}))
			if tc.held {
				s.Inventories = func(context.Context) []debrid.KeepInventory {
					return []debrid.KeepInventory{{ProviderID: "p", Fingerprint: "fp", Items: map[string][]debrid.KeepItem{fixtureHash: {{ID: "a"}}}, Files: func(context.Context, string, string) ([]debrid.KeepFile, error) {
						return []debrid.KeepFile{file(member)}, nil
					}}}
				}
			}
			if tc.failing {
				s.Inventories = func(context.Context) []debrid.KeepInventory {
					return []debrid.KeepInventory{{ProviderID: "p", Fingerprint: "fp", Items: map[string][]debrid.KeepItem{many[maxCandidates].InfoHash: {{ID: "a"}}}, Files: func(context.Context, string, string) ([]debrid.KeepFile, error) {
						return nil, core.ErrSourceUnavailable
					}}}
				}
			}
			if tc.missing {
				s.Vault = missingPayload{s.Vault}
			}
			if tc.picked {
				got := must(s.Store.Job(t.Context(), j.ID))
				got.Reason, got.Status = keep.ReasonPicked, keep.JobParked
				got.ResumeRelease = Resume{Version: 1, Source: pack.IndexerID, Release: pack.ID}.encode()
				j = must(s.Store.UpdateJob(t.Context(), got))
			}
			for i, p := range tc.passes {
				s.Search = func(context.Context, *core.Title, string) ([]core.Release, error) { return p.search(tc.rows) }
				got, waits := shareRun(t, &s, j)
				if waits != p.waits {
					t.Fatalf("pass %d: share waits %d, want %d (%s %q %q)", i, waits, p.waits, got.Status, got.Reason, got.ResumeRelease)
				}
				var r Resume
				if p.cursor && (json.Unmarshal([]byte(got.ResumeRelease), &r) != nil || r.Prefix == "" || r.Offset != maxCandidates) {
					t.Fatalf("pass %d: cursor lost: %q", i, got.ResumeRelease)
				}
			}
		})
	}
}
