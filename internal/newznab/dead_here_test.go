package newznab

import (
	"errors"
	"testing"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/vault"
)

// The owner's check of an indexer release Play refuses (its stored copy was
// proved dead on the current providers) finds that stored record without a
// download, through any identity the release has; every other release is
// left to the ordinary check. Once a check finds the copy whole, Play serves
// it again, still without a download.
func TestDeadHereKeyNamesTheStoredRecord(t *testing.T) {
	for _, path := range []string{"sqlite", "pg"} {
		for _, tc := range []struct {
			name, dead string
			pack       bool
			found      bool
		}{
			{"proved dead here", "S1", false, true},
			{"proved dead here, asked for an episode of the pack", "S1", true, true},
			{"seen dead mid-play here", "p.S1", false, false},
			{"proved dead on other providers", "S0", false, false},
			{"healthy", "", false, false},
		} {
			t.Run(path+"/"+tc.name, func(t *testing.T) {
				run := newNeverTwiceRun(t, playableNZB, path)
				run.do("play:idx1:g1:l1")
				stored, _, err := run.lib.ByAlias(t.Context(), "idx1", releaseID("idx1", "g1", ""))
				if err != nil || stored == "" {
					t.Fatalf("not stored: %v", err)
				}
				if tc.dead != "" {
					run.do("dead:" + tc.dead + ":idx1:g1")
				}
				rel := run.release("idx1", "g1", "l1")
				if tc.pack {
					rel.Target = &core.ReleaseTarget{PackID: rel.ID}
					rel.ID += "-e2"
				}
				m := &Manager{clients: []*Client{run.clients["idx1"], run.clients["idx2"]}}
				grabs := run.grabs.Load()
				k, err := m.DeadHereKey(t.Context(), rel)
				if err != nil {
					t.Fatal(err)
				}
				if want := map[bool]vault.Key{true: stored, false: ""}[tc.found]; k != want {
					t.Fatalf("key %q, want %q", k, want)
				}
				if run.grabs.Load() != grabs {
					t.Fatal("the lookup downloaded")
				}
				if !tc.found {
					return
				}
				if _, err := run.clients["idx1"].FetchNZB(t.Context(), rel); !errors.Is(err, core.ErrReleaseRejected) {
					t.Fatalf("Play before the check: %v, want refused", err)
				}
				if err := vault.MarkChecked(t.Context(), run.lib, k, vault.HealthOK, "S1"); err != nil {
					t.Fatal(err)
				}
				if body, err := run.clients["idx1"].FetchNZB(t.Context(), rel); err != nil || len(body) == 0 {
					t.Fatalf("Play after a healthy check: %v", err)
				}
				if run.grabs.Load() != grabs {
					t.Fatal("Play downloaded again")
				}
				if k, err := m.DeadHereKey(t.Context(), rel); err != nil || k != "" {
					t.Fatalf("after a healthy check: %q %v", k, err)
				}
			})
		}
	}
}
