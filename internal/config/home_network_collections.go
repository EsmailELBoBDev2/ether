package config

import (
	"os"
	"slices"
	"strings"
)

const HomeNetworkCollectionsEnv = "ETHER_HOME_NETWORK_COLLECTIONS"

var defaultHomeNetworkCollections = []string{
	"HBO Max", "Netflix", "Disney+", "Hulu", "Prime Video",
	"Apple TV+", "Paramount+", "Peacock", "Starz", "AMC+",
}

func HomeNetworkCollectionsEnvironmentSet() bool {
	_, ok := os.LookupEnv(HomeNetworkCollectionsEnv)
	return ok
}

// EffectiveHomeNetworkCollections keeps nil (the starter set) distinct from
// an explicitly empty list (hide the row).
func (p Personalize) EffectiveHomeNetworkCollections() []string {
	if raw, ok := os.LookupEnv(HomeNetworkCollectionsEnv); ok {
		if strings.TrimSpace(raw) == "" {
			return []string{}
		}
		return strings.Split(raw, ",")
	}
	if p.HomeNetworkCollections == nil {
		return slices.Clone(defaultHomeNetworkCollections)
	}
	return p.HomeNetworkCollections
}
