package main

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

func TestPostgresAppUpgradeShards(t *testing.T) {
	const (
		upgrade   = "app-upgrade"
		older     = "app-upgrade-older"
		preListen = "app-upgrade-pre-listen"
	)
	var workflow struct {
		Jobs struct {
			Postgres struct {
				Strategy struct {
					Matrix struct {
						Package []string
						Include []struct {
							Package string
							Shard   string
							Run     string
							Skip    string
						}
					}
				}
			}
		}
	}
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", workflowPath))
	if err != nil {
		t.Fatal(err)
	}
	if err := yaml.Unmarshal(raw, &workflow); err != nil {
		t.Fatal(err)
	}
	matrix := workflow.Jobs.Postgres.Strategy.Matrix
	if slices.Contains(matrix.Package, "app") {
		t.Fatal("the PostgreSQL base matrix would run app separately from its shards")
	}
	var appLines []*line
	for _, row := range matrix.Include {
		if row.Package != "app" {
			continue
		}
		l := &line{shard: row.Shard}
		if row.Run != "" {
			l.run, err = parsePattern(row.Run)
			if err != nil {
				t.Fatalf("%s -run: %v", row.Shard, err)
			}
		}
		if row.Skip != "" {
			l.skip, err = parsePattern(row.Skip)
			if err != nil {
				t.Fatalf("%s -skip: %v", row.Shard, err)
			}
		}
		appLines = append(appLines, l)
	}

	const app = "github.com/braedonsaunders/ether/internal/app"
	packages, err := importPaths("linux", []string{app + "/..."})
	if err != nil {
		t.Fatal(err)
	}
	moved := map[string]string{
		"TestOnlineUpgradeFromOlderReleasesMatchesOffline":            older,
		"TestOnlineUpgradeFromOlderReleasesBySwapsMatchesOffline":     older,
		"TestOnlineUpgradeFromOlderReleasesMatchesOfflinePostgres":    older,
		"TestUpgradeFromReleaseWorkBeforeListeningIsConstant":         preListen,
		"TestUpgradeFromReleaseWorkBeforeListeningIsConstantPostgres": preListen,
	}
	oldRun := regexp.MustCompile(`^Test(Upgrade|Online)`)
	for _, pkg := range packages {
		names, err := listTests("linux", pkg)
		if err != nil {
			t.Fatal(err)
		}
		if pkg == app {
			for name := range moved {
				if !slices.Contains(names, name) {
					t.Errorf("%s is missing from the app tests", name)
				}
			}
			// Similar future test names still belong to the original shard.
			names = append(names, "TestOnlineUpgradeFromOlderReleasesMatchesOfflineExtra", "TestUpgradeFromReleaseWorkBeforeListeningIsConstantPostgresExtra")
		}
		for _, name := range names {
			inUpgrade := oldRun.MatchString(name)
			want := upgrade
			if shard := moved[name]; pkg == app && shard != "" {
				want = shard
			}
			var selected []string
			for _, l := range appLines {
				if !l.whole(name) && !l.some(name) {
					continue
				}
				if inUpgrade {
					selected = append(selected, l.shard)
					if l.some(name) || l.partial(name) {
						t.Errorf("%s.%s must run with all its subtests in %s", pkg, name, l.shard)
					}
				} else if strings.HasPrefix(l.shard, upgrade) {
					t.Errorf("%s selects %s.%s outside the original upgrade shard", l.shard, pkg, name)
				}
			}
			if inUpgrade && !slices.Equal(selected, []string{want}) {
				t.Errorf("%s.%s must run exactly once in %s, found %v", pkg, name, want, selected)
			}
		}
	}
}
