package catalog

import (
	"strings"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

func init() {
	store.Register("catalog", 92, `CREATE INDEX catalog_release_evidence_resolution ON catalog_release_evidence(policy,height,verified_until,rating_key) WHERE height>0;`)
}

// Recorded release heights carry nominal dimensions. The bounds also admit
// estimates between the common release heights without admitting zero.
var releaseResolutionBounds = map[int][2]int{
	240:  {1, 400},
	480:  {400, 560},
	576:  {560, 700},
	720:  {700, 1000},
	1080: {1000, 1200},
	1440: {1200, 1800},
	2160: {1800, 4320},
	4320: {4320, 0},
}

func (c *Catalog) playableResolutionSQL(alias string, f core.Filter) (string, []any) {
	if len(f.PlayableResolutions) == 0 && len(f.ExcludePlayableResolutions) == 0 {
		return "", nil
	}
	var predicates []string
	var args []any
	add := func(tiers []int, negate bool) {
		keys, values := c.playableResolutionKeys(tiers, f)
		op := " IN "
		if negate {
			op = " NOT IN "
		}
		predicates = append(predicates, alias+".key"+op+"("+keys+")")
		args = append(args, values...)
	}
	// A negative filter still requires at least one known playable version.
	// A version with no recorded resolution is unknown in either direction.
	add(f.PlayableResolutions, false)
	if len(f.ExcludePlayableResolutions) > 0 {
		add(f.ExcludePlayableResolutions, true)
	}
	return strings.Join(predicates, " AND "), args
}

func (c *Catalog) playableResolutionKeys(tiers []int, f core.Filter) (string, []any) {
	const evidence = "SELECT ev.rating_key FROM catalog_release_evidence ev WHERE ev.policy=? AND ev.height>0 AND ev.verified_until>?"
	policy, now := c.evidencePolicy(), c.now().Unix()
	if len(tiers) == 0 {
		return evidence, []any{policy, now}
	}
	var queries []string
	var args []any
	for _, tier := range tiers {
		bounds, ok := releaseResolutionBounds[tier]
		if !ok {
			continue
		}
		query := evidence + " AND ev.height>=?"
		args = append(args, policy, now, bounds[0])
		if bounds[1] != 0 {
			query += " AND ev.height<?"
			args = append(args, bounds[1])
		}
		queries = append(queries, query)
	}
	if len(queries) == 0 {
		return "SELECT NULL WHERE 1=0", nil
	}
	return strings.Join(queries, " UNION ALL "), args
}
