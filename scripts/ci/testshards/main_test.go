package main

import (
	"path/filepath"
	"regexp"
	"slices"
	"strings"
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

func TestLinuxAppGIShards(t *testing.T) {
	const (
		appPackage   = "./internal/app"
		giShard      = "app-2-gi"
		homeShard    = "app-2-gi-home-upgrade"
		homeTestName = "TestHomeDuringUpgradeIsConstantAndCached"
	)
	lines, err := readTable(filepath.Join("..", "..", "..", tablePath))
	if err != nil {
		t.Fatal(err)
	}
	names, err := listTests("linux", "github.com/braedonsaunders/ether/internal/app")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(names, homeTestName) {
		t.Fatalf("%s is missing from the Linux app tests", homeTestName)
	}
	var appLines []*line
	for _, l := range lines {
		if l.os == "linux" && (slices.Contains(l.packages, appPackage) || slices.Contains(l.packages, appPackage+"/...")) {
			appLines = append(appLines, l)
		}
	}
	gi := regexp.MustCompile(`^Test[G-I]`)
	for _, name := range names {
		inGI := gi.MatchString(name)
		wantShard := giShard
		if name == homeTestName {
			wantShard = homeShard
		}
		var selected []string
		for _, l := range appLines {
			if !l.whole(name) && !l.some(name) {
				continue
			}
			if inGI {
				selected = append(selected, l.shard)
				if l.some(name) || l.partial(name) {
					t.Errorf("%s must run with all its subtests, found a partial selection in %s", name, l)
				}
			} else if l.shard == giShard || l.shard == homeShard {
				t.Errorf("%s selects %s outside G-I", l, name)
			}
		}
		if inGI && !slices.Equal(selected, []string{wantShard}) {
			t.Errorf("%s must run exactly once in %s, found %v", name, wantShard, selected)
		}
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

func TestLinuxPlexQZShards(t *testing.T) {
	const (
		plexTree  = "./internal/frontends/plex/..."
		catchAll  = "plex-q-z"
		playlists = "plex-q-z-smart-playlists"
	)
	lines, err := readTable(filepath.Join("..", "..", "..", tablePath))
	if err != nil {
		t.Fatal(err)
	}
	plexLines := map[string]*line{}
	for _, l := range lines {
		if l.os != "linux" || (l.shard != catchAll && l.shard != playlists) {
			continue
		}
		if l.custom || !slices.Equal(l.packages, []string{plexTree}) || plexLines[l.shard] != nil {
			t.Fatalf("%s must be the only row for its shard and run the whole Plex package tree", l)
		}
		plexLines[l.shard] = l
	}
	if plexLines[catchAll] == nil || plexLines[playlists] == nil {
		t.Fatalf("expected both %s and %s in the Linux table", catchAll, playlists)
	}

	oldSkip := regexp.MustCompile(`^Test[A-P]`)
	check := func(pkg, name string) {
		t.Helper()
		var selected []string
		for _, l := range plexLines {
			if l.some(name) || l.partial(name) {
				t.Errorf("%s: %s must run with all its subtests in %s", pkg, name, l)
			}
			if l.whole(name) {
				selected = append(selected, l.shard)
			}
		}
		if oldSkip.MatchString(name) {
			if len(selected) != 0 {
				t.Errorf("%s: %s was excluded by the old shard, now selected by %v", pkg, name, selected)
			}
			return
		}
		if len(selected) != 1 {
			t.Errorf("%s: %s must run in exactly one of the split shards, found %v", pkg, name, selected)
		}
		if strings.HasPrefix(name, "Test") && strings.Contains(name, "SmartPlaylist") && !slices.Equal(selected, []string{playlists}) {
			t.Errorf("%s: %s must run in %s, found %v", pkg, name, playlists, selected)
		}
	}
	for _, name := range []string{"Test", "Test_Example", "Test1", "TestÉclair", "FuzzExample", "Example", "TestNewSmartPlaylist"} {
		check("sample names", name)
	}
	packages, err := importPaths("linux", []string{"github.com/braedonsaunders/ether/internal/frontends/plex/..."})
	if err != nil {
		t.Fatal(err)
	}
	for _, pkg := range packages {
		names, err := listTests("linux", pkg)
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range names {
			check(pkg, name)
		}
	}
}
