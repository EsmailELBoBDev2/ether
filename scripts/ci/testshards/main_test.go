package main

import (
	"path/filepath"
	"regexp"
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

func TestLinuxAppJLShards(t *testing.T) {
	const appPackage = "./internal/app"
	lines, err := readTable(filepath.Join("..", "..", "..", tablePath))
	if err != nil {
		t.Fatal(err)
	}
	names, err := listTests("linux", "github.com/braedonsaunders/ether/internal/app")
	if err != nil {
		t.Fatal(err)
	}
	var appLines []*line
	for _, l := range lines {
		if l.os == "linux" && (slices.Contains(l.packages, appPackage) || slices.Contains(l.packages, appPackage+"/...")) {
			appLines = append(appLines, l)
		}
	}
	jl := regexp.MustCompile(`^Test[J-L]`)
	for _, name := range names {
		inJL := jl.MatchString(name)
		var selected []string
		for _, l := range appLines {
			if !l.whole(name) && !l.some(name) {
				continue
			}
			isJLShard := l.shard == "app-2-jl" || l.shard == "app-2-jl-keep-library"
			if inJL {
				selected = append(selected, l.shard)
				if !isJLShard || l.some(name) || l.partial(name) {
					t.Errorf("%s must run whole in a J-L shard, found %s", name, l)
				}
			} else if isJLShard {
				t.Errorf("%s selects %s outside J-L", l, name)
			}
		}
		if inJL && len(selected) != 1 {
			t.Errorf("%s must run exactly once, found %v", name, selected)
		}
	}
}
