package mediabrowser

import (
	"net/http"
	"strings"

	"github.com/braedonsaunders/ether/internal/core"
)

func boxSetOrder(r *http.Request) core.CollectionOrderRequest {
	query := r.URL.Query()
	var sort, direction string
	for key := range query {
		switch strings.ToLower(key) {
		case "sortby":
			sort = query.Get(key)
		case "sortorder":
			direction = query.Get(key)
		}
	}
	field, _, _ := strings.Cut(sort, ",")
	firstDirection, _, _ := strings.Cut(direction, ",")
	desc := strings.EqualFold(firstDirection, "descending")
	switch strings.ToLower(field) {
	case "sortname", "name":
		return core.CollectionOrderRequest{Mode: core.CollectionOrderAlphabetical, Reverse: desc}
	case "datecreated", "premieredate":
		return core.CollectionOrderRequest{Mode: core.CollectionOrderNewest, Reverse: !desc}
	case "datemodified", "dateupdated":
		return core.CollectionOrderRequest{Mode: core.CollectionOrderUpdated, Reverse: !desc}
	case "childcount":
		return core.CollectionOrderRequest{Mode: core.CollectionOrderSize, Reverse: !desc}
	}
	return core.CollectionOrderRequest{}
}
