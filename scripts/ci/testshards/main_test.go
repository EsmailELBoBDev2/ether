package main

import (
	"path/filepath"
	"slices"
	"testing"
)

func TestLinuxUpgradeSwapShards(t *testing.T) {
	lines, err := readTable(filepath.Join("..", "..", "..", tablePath))
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		shard string
		name  string
	}{
		{"app-upgrade-swaps", "TestOnlineUpgradeBySwapsMatchesOfflineUpgrade"},
		{"app-upgrade-older-swaps", "TestOnlineUpgradeFromOlderReleasesBySwapsMatchesOffline"},
	} {
		t.Run(tc.shard, func(t *testing.T) {
			var selected []string
			for _, l := range lines {
				if l.os != "linux" {
					continue
				}
				if l.shard == tc.shard && (l.custom || !slices.Equal(l.packages, []string{"./internal/app"}) || patternText(l.run) != "^"+tc.name+"$" || l.skip.set()) {
					t.Errorf("%s must select exactly %s and all its subtests in ./internal/app", l, tc.name)
				}
				if (slices.Contains(l.packages, "./internal/app") || slices.Contains(l.packages, "./internal/app/...")) && (l.whole(tc.name) || l.some(tc.name)) {
					selected = append(selected, l.shard)
				}
			}
			if !slices.Equal(selected, []string{tc.shard}) {
				t.Errorf("%s selects %v, want only %s", tc.name, selected, tc.shard)
			}
		})
	}
}
