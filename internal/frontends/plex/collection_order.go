package plex

import (
	"context"
	"fmt"
	"strings"

	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/frontends/plex/model"
)

// Plex can send its default titleSort when loading the Collections tab.
// Treat that as the server order when the owner has selected one.
func (s *Server) sectionCollectionOrder(ctx context.Context, sub, sort string) (frontend.CollectionOrderRequest, bool, error) {
	order := plexCollectionOrder(sort)
	switch strings.ToLower(sort) {
	case "", "titlesort", "titlesort:asc":
		if source, ok := s.collections().(frontend.CollectionTabOrderSource); ok && sub == "collections" {
			mode, err := source.CollectionTabOrder(ctx)
			if err != nil {
				return order, false, err
			}
			if mode.Valid() && mode != frontend.CollectionOrderExisting {
				// Let the shared collection readers apply their configured order.
				return frontend.CollectionOrderRequest{}, true, nil
			}
		}
	}
	return order, false, nil
}

func applySectionCollectionRank(rows []model.Metadata, offset int) {
	for i := range rows {
		rank := offset + i + 1
		rows[i].Index = model.Ptr(rank)
		// Clients that sort the response by titleSort keep the server order
		// across pages. Title and collection detail keep their original values.
		rows[i].TitleSort = fmt.Sprintf("%020d", rank)
	}
}

func plexCollectionOrder(sort string) frontend.CollectionOrderRequest {
	field, _, _ := strings.Cut(sort, ",")
	name, direction, _ := strings.Cut(field, ":")
	switch strings.ToLower(name) {
	case "title", "titlesort":
		return frontend.CollectionOrderRequest{Mode: frontend.CollectionOrderAlphabetical, Reverse: strings.EqualFold(direction, "desc")}
	case "addedat", "originallyavailableat":
		return frontend.CollectionOrderRequest{Mode: frontend.CollectionOrderNewest, Reverse: !strings.EqualFold(direction, "desc")}
	case "updatedat":
		return frontend.CollectionOrderRequest{Mode: frontend.CollectionOrderUpdated, Reverse: !strings.EqualFold(direction, "desc")}
	case "childcount":
		return frontend.CollectionOrderRequest{Mode: frontend.CollectionOrderSize, Reverse: !strings.EqualFold(direction, "desc")}
	}
	return frontend.CollectionOrderRequest{}
}
