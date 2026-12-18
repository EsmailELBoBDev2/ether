package pluginitems

import "strconv"

// A facet seek supplies an equality prefix to the admission order index.
type shelfFacetSeek struct {
	kind, field, value, cast string
}

func shelfFacetSeeks(c browseFacetClause) []shelfFacetSeek {
	if c.negate || c.isRange {
		return nil
	}
	var out []shelfFacetSeek
	switch c.kind {
	case clauseText:
		for _, value := range c.vals {
			out = append(out, shelfFacetSeek{kind: "text", field: c.key, value: value})
		}
	case clausePeople:
		for _, id := range c.pids {
			out = append(out, shelfFacetSeek{kind: "int", field: c.key, value: strconv.FormatInt(id, 10)})
		}
	case clausePersonID:
		for _, field := range c.peopleFields {
			out = append(out, shelfFacetSeek{kind: "int", field: field, value: strconv.FormatInt(c.pids[0], 10)})
		}
	case clauseInt, clauseFloat:
		for _, d := range c.disjuncts {
			for _, arg := range d.args {
				switch n := arg.(type) {
				case int64:
					out = append(out, shelfFacetSeek{kind: "int", field: c.key, value: strconv.FormatInt(n, 10)})
				case float64:
					out = append(out, shelfFacetSeek{kind: "real", field: c.key, value: strconv.FormatFloat(n, 'g', -1, 64), cast: "DOUBLE PRECISION"})
				}
			}
		}
	case clauseDisjunction:
		for _, alt := range c.alternatives {
			seeks := shelfFacetSeeks(alt)
			if len(seeks) == 0 {
				return nil
			}
			out = append(out, seeks...)
		}
	}
	return out
}
