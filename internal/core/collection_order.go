package core

import "context"

type CollectionTabOrder string

const (
	CollectionOrderAlphabetical CollectionTabOrder = "alphabetical"
	CollectionOrderNewest       CollectionTabOrder = "newest"
	CollectionOrderUpdated      CollectionTabOrder = "updated"
	CollectionOrderSize         CollectionTabOrder = "size"
	CollectionOrderCustom       CollectionTabOrder = "custom"
	CollectionOrderExisting     CollectionTabOrder = "existing"
)

func (m CollectionTabOrder) Valid() bool {
	switch m {
	case CollectionOrderAlphabetical, CollectionOrderNewest, CollectionOrderUpdated, CollectionOrderSize, CollectionOrderCustom, CollectionOrderExisting:
		return true
	}
	return false
}

type CollectionOrderRequest struct {
	Mode    CollectionTabOrder
	Reverse bool
}

// SQL uses the stored server-wide values, so filtering a library or a
// viewer's visible members never changes the relative order of collections.
func (o CollectionOrderRequest) SQL(sortTitle string) string {
	desc, asc := " DESC", " ASC"
	if o.Reverse {
		desc, asc = asc, desc
	}
	switch o.Mode {
	case CollectionOrderAlphabetical:
		return " ORDER BY " + sortTitle + asc + ",id"
	case CollectionOrderNewest:
		return " ORDER BY created_at" + desc + ",id" + desc
	case CollectionOrderUpdated:
		return " ORDER BY CASE WHEN changed_at>updated_at THEN changed_at ELSE updated_at END" + desc + ",id" + desc
	case CollectionOrderSize:
		return " ORDER BY item_count" + desc + ",id"
	case CollectionOrderCustom:
		return " ORDER BY app_position,id"
	default:
		return " ORDER BY builtin DESC,browse_anchor,browse_rank,id"
	}
}

type collectionOrderKey struct{}

func WithCollectionOrder(ctx context.Context, order CollectionOrderRequest) context.Context {
	return context.WithValue(ctx, collectionOrderKey{}, order)
}

func RequestedCollectionOrder(ctx context.Context) CollectionOrderRequest {
	order, _ := ctx.Value(collectionOrderKey{}).(CollectionOrderRequest)
	return order
}

func (c Collection) EffectiveSortTitle() string {
	if c.SortTitle != "" {
		return c.SortTitle
	}
	return c.Title
}
