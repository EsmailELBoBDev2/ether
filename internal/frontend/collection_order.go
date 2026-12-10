package frontend

import "github.com/braedonsaunders/ether/internal/core"

type CollectionOrderRequest = core.CollectionOrderRequest

const (
	CollectionOrderAlphabetical = core.CollectionOrderAlphabetical
	CollectionOrderNewest       = core.CollectionOrderNewest
	CollectionOrderUpdated      = core.CollectionOrderUpdated
	CollectionOrderSize         = core.CollectionOrderSize
)

var WithCollectionOrder = core.WithCollectionOrder
