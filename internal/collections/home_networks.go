package collections

import (
	"cmp"
	"context"
	"hash/fnv"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/reqmemo"
)

const networkTitleWindow = 200

// The TMDB brand images are independent of catalogue membership.
var networkLogos = map[string]string{
	"hbo max":     "/aS2zvJWn9mwiCOeaaCkIh4wleZS.jpg",
	"netflix":     "/9A1JSVmSxsyaBK4SUFsYVqbAYfW.jpg",
	"disney+":     "/dgPueyEdOwpQ10fjuhL2WYFQwQs.jpg",
	"hulu":        "/giwM8XX4V2AQb9vsoN7yti82tKK.jpg",
	"prime video": "/68MNrwlkpF7WnmNPXLah69CR5cb.jpg",
	"apple tv+":   "/A3WLxoSkmuxwaQkpfwL6H8WwWwM.jpg",
	"paramount+":  "/fts6X10Jn4QT0X6ac3udKEn2tJA.jpg",
	"peacock":     "/d9cPwjnMYUEdjsfPuX96akc807z.jpg",
	"starz":       "/pDcaPupcS7YxKce2sQePrq8k1gK.jpg",
	"amc+":        "/j96rCGRPVyOWkXAJXVffl3Jy3OR.jpg",
}

var networkAliases = map[string][]string{
	"hbo max":   {"Max"},
	"apple tv+": {"Apple TV"},
	"amc+":      {"AMC Plus"},
}

var networkLogoPath = regexp.MustCompile(`^/[a-zA-Z0-9_-]+\.(jpg|png|webp)$`)

type homeNetwork struct {
	card  core.Collection
	names []string
}

func WithHomeNetworkCollections(names func() []string, filters func(context.Context, *core.User) ([]core.Filter, error),
	memo func(string, func() (core.Title, error)) (core.Title, error)) Option {
	return func(s *Service) {
		s.homeNetworkNames, s.homeNetworkFilters, s.homeNetworkMemo = names, filters, memo
	}
}

func (s *Service) homeNetworks() []homeNetwork {
	if s.homeNetworkNames == nil {
		return nil
	}
	var networks []homeNetwork
	seen := map[core.RatingKey]bool{}
	for _, raw := range s.homeNetworkNames() {
		name, logo, _ := strings.Cut(raw, "|")
		name = strings.TrimSpace(name)
		if name == "" || len(name) > 80 {
			continue
		}
		fold := strings.ToLower(name)
		hash := fnv.New64a()
		_, _ = hash.Write([]byte(fold))
		key := core.HomeNetworkKey(hash.Sum64())
		if seen[key] {
			continue
		}
		seen[key] = true
		if logo = strings.TrimSpace(logo); !networkLogoPath.MatchString(logo) {
			logo = networkLogos[strings.ToLower(name)]
		}
		names := append([]string{name}, networkAliases[strings.ToLower(name)]...)
		networks = append(networks, homeNetwork{core.Collection{Key: key, Title: name, Kind: "network", LogoPath: logo, PosterPath: logo}, names})
		if len(networks) == core.MaxCollectionCards {
			break
		}
	}
	return networks
}

func (s *Service) HomeNetworkKeys() []core.RatingKey {
	var keys []core.RatingKey
	for _, n := range s.homeNetworks() {
		keys = append(keys, n.card.Key)
	}
	return keys
}

type networkFacetSource interface {
	HomeNetworkPresent(context.Context, core.Filter, string, func(string, func() (core.Title, error)) (core.Title, error)) (core.Title, error)
	HomeNetworkFacet(context.Context, core.Filter, string, int) ([]core.Title, error)
}

func (s *Service) networkFilters(ctx context.Context, u *core.User) ([]core.Filter, error) {
	return reqmemo.Do(ctx, "home-network-filters:"+strconv.FormatInt(u.ID, 10), func() ([]core.Filter, error) {
		return s.homeNetworkFilters(ctx, u)
	})
}

func (s *Service) networkCard(ctx context.Context, u *core.User, n homeNetwork) (*core.Collection, error) {
	if u == nil {
		return nil, nil
	}
	return reqmemo.Do(ctx, "home-network-card:"+strconv.FormatInt(u.ID, 10)+":"+n.card.Key.String(), func() (*core.Collection, error) {
		source, ok := s.cat.(networkFacetSource)
		if !ok {
			return nil, nil
		}
		filters, err := s.networkFilters(ctx, u)
		if err != nil {
			return nil, err
		}
		for _, f := range filters {
			for _, name := range n.names {
				found, err := source.HomeNetworkPresent(ctx, f, name, s.homeNetworkMemo)
				if err != nil {
					return nil, err
				}
				if found.Key != 0 {
					return &n.card, nil
				}
			}
		}
		return nil, nil
	})
}

func (s *Service) networkWindow(ctx context.Context, u *core.User, key core.RatingKey) (core.Collection, []core.Title, error) {
	source, ok := s.cat.(networkFacetSource)
	if !ok || u == nil {
		return core.Collection{}, nil, core.ErrNotFound
	}
	ctx = core.WithCatalogViewer(ctx, u)
	for _, n := range s.homeNetworks() {
		if n.card.Key != key {
			continue
		}
		filters, err := s.networkFilters(ctx, u)
		if err != nil {
			return core.Collection{}, nil, err
		}
		var titles []core.Title
		seen := map[core.RatingKey]bool{}
		for _, f := range filters {
			for _, name := range n.names {
				items, err := source.HomeNetworkFacet(ctx, f, name, networkTitleWindow)
				if err != nil {
					return core.Collection{}, nil, err
				}
				if len(items) == 0 {
					// A sparse share can have visible titles outside both
					// ranked cohorts. Keep the same presence proof as Home.
					item, err := source.HomeNetworkPresent(ctx, f, name, s.homeNetworkMemo)
					if err != nil {
						return core.Collection{}, nil, err
					}
					if item.Key != 0 {
						items = []core.Title{item}
					}
				}
				for _, item := range items {
					if !seen[item.Key] {
						titles = append(titles, item)
						seen[item.Key] = true
					}
				}
			}
		}
		if len(titles) == 0 {
			break
		}
		slices.SortFunc(titles, func(a, b core.Title) int {
			return cmp.Or(cmp.Compare(b.Popularity, a.Popularity), b.Released.Compare(a.Released), cmp.Compare(a.Key, b.Key))
		})
		return n.card, titles[:min(len(titles), networkTitleWindow)], nil
	}
	return core.Collection{}, nil, core.ErrNotFound
}

func (s *Service) networkCardPage(ctx context.Context, u *core.User, key core.RatingKey, after int64, offset, limit int, layout *core.Collection) ([]core.CollectionCardMember, string, error) {
	card, titles, err := s.networkWindow(ctx, u, key)
	if err != nil {
		return nil, "", err
	}
	keys := make([]core.RatingKey, len(titles))
	for i, title := range titles {
		keys[i] = title.Key
	}
	if layout != nil {
		*layout = card
	}
	var members []core.CollectionCardMember
	for i, title := range titles {
		if i < offset || int64(i) <= after {
			continue
		}
		if len(members) >= limit {
			break
		}
		members = append(members, core.CollectionCardMember{Position: int64(i), Key: title.Key})
	}
	return members, buildHash(core.CollectionSpec{}, keys, nil), nil
}
