package plex

import (
	"strings"

	"github.com/braedonsaunders/ether/internal/core"
)

func plexCollectionOrder(sort string) core.CollectionOrderRequest {
	field, _, _ := strings.Cut(sort, ",")
	name, direction, _ := strings.Cut(field, ":")
	switch strings.ToLower(name) {
	case "title", "titlesort":
		return core.CollectionOrderRequest{Mode: core.CollectionOrderAlphabetical, Reverse: strings.EqualFold(direction, "desc")}
	case "addedat", "originallyavailableat":
		return core.CollectionOrderRequest{Mode: core.CollectionOrderNewest, Reverse: !strings.EqualFold(direction, "desc")}
	case "updatedat":
		return core.CollectionOrderRequest{Mode: core.CollectionOrderUpdated, Reverse: !strings.EqualFold(direction, "desc")}
	case "childcount":
		return core.CollectionOrderRequest{Mode: core.CollectionOrderSize, Reverse: !strings.EqualFold(direction, "desc")}
	}
	return core.CollectionOrderRequest{}
}
