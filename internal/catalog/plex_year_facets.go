package catalog

import (
	"context"
	"strconv"

	"github.com/braedonsaunders/ether/internal/core"
)

// PlexYearFacets returns section labels. Plex's year and decade directories
// display neither title counts nor popularity order.
func (c *Catalog) PlexYearFacets(ctx context.Context, f core.Filter, facet string) ([]core.FacetValue, error) {
	f = c.viewerPaging(ctx, f)
	where, args, err := c.browseWhere(f)
	if err != nil {
		return nil, err
	}
	if values, ok, err := c.facetFromTally(ctx, f, facet, where, args); err != nil || ok {
		for i := range values {
			values[i].Title = values[i].Key
			if facet == "decade" {
				values[i].Title += "s"
			}
		}
		return values, err
	}

	hint := ""
	if f.Type == core.TypeMovie || f.Type == core.TypeShow {
		hint = c.indexedBy(plexClientCoverName("year", true))
	}
	rows, err := c.db.QueryContext(ctx, "SELECT DISTINCT t.year FROM catalog_titles t"+hint+
		" WHERE ("+where+") AND t.year>0 ORDER BY t.year DESC", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []core.FacetValue
	last := 0
	for rows.Next() {
		var year int
		if err := rows.Scan(&year); err != nil {
			return nil, err
		}
		if facet == "decade" {
			year = year / 10 * 10
		}
		if len(out) > 0 && year == last {
			continue
		}
		last = year
		label := strconv.Itoa(year)
		title := label
		if facet == "decade" {
			title += "s"
		}
		out = append(out, core.FacetValue{Key: label, Title: title})
	}
	return out, rows.Err()
}
