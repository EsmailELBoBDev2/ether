package pluginitems

import (
	"strings"

	"github.com/braedonsaunders/ether/internal/store"
)

// The index order is part of the page shape. Each rating partition contributes
// at most one page to the final merge, even if intervening bands have millions
// of titles.
var shelfRatingSorts = []string{"released", "added_at", "rating", "sort_title", "year", "idx", "track_order"}

func init() {
	var ddl strings.Builder
	for _, field := range shelfRatingSorts {
		tie := "ASC"
		if field == "track_order" {
			tie = "DESC"
		}
		for _, dir := range []string{"ASC", "DESC"} {
			ddl.WriteString("CREATE INDEX " + shelfRatingIndex(field, dir) + " ON plugin_items(library_id,level,rating_level," + field + " " + dir + ",item_ref ")
			if dir == "DESC" {
				ddl.WriteString(tie)
			} else {
				ddl.WriteString("ASC")
			}
			ddl.WriteString(");\n")
		}
	}
	store.Register("pluginitems", 80, ddl.String())
}

func shelfRatingIndex(field, dir string) string {
	return "plugin_shelf_rating_" + field + "_" + strings.ToLower(dir)
}

func (p browseQueryPlan) shelfRatingPage(pg bool, cols, where string, args []any, order string, limit int) (string, []any) {
	col := strings.TrimPrefix(strings.Fields(order)[0], "i.")
	dir := "ASC"
	if strings.Contains(order, " DESC,") {
		dir = "DESC"
	}
	if p.driver != nil && p.driver.existsSQL != "" {
		where += p.driver.existsSQL
		args = append(append([]any(nil), args...), p.driver.existsArgs...)
	}
	var params []any
	var arms []string
	for band := 1; band <= p.ratingCap; band++ {
		var query string
		var bandArgs []any
		if p.shelfRelease != nil {
			query, bandArgs = p.shelfReleasePage(pg, cols+",i.released AS order_value", where, args, order, limit, band)
		} else {
			source := "plugin_items i"
			if !pg {
				source += " INDEXED BY " + shelfRatingIndex(col, dir)
			}
			query = "SELECT " + cols + ",i." + col + " AS order_value FROM " + source +
				" WHERE (" + where + ") AND i.rating_level=? ORDER BY " + order + " LIMIT ?"
			bandArgs = append(append([]any(nil), args...), band, limit)
		}
		arms = append(arms, "SELECT * FROM ("+query+") band")
		params = append(params, bandArgs...)
	}
	tie := "ASC"
	if col == "track_order" {
		tie = dir
	}
	return "SELECT " + strings.ReplaceAll(cols, "i.", "bands.") + " FROM (" + strings.Join(arms, " UNION ALL ") + ") bands ORDER BY order_value " + dir +
		",item_ref " + tie + " LIMIT ?", append(params, limit)
}
