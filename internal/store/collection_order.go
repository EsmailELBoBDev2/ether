package store

import "github.com/braedonsaunders/ether/internal/core"

// CollectionOrderSQL is shared by the indexed pager and the collection editor.
func CollectionOrderSQL(d Dialect, order core.CollectionOrderRequest) string {
	title := `CASE WHEN json_valid(spec_json) THEN COALESCE(NULLIF(TRIM(json_extract(spec_json,'$.sortTitle')),''),json_extract(spec_json,'$.name'),'') ELSE '' END`
	if d == Postgres {
		title = `COALESCE(NULLIF(TRIM(spec_json::jsonb->>'sortTitle'),''),spec_json::jsonb->>'name','')`
	}
	return order.SQL("LOWER(" + title + ")")
}
