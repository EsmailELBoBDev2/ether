package mediux

import (
	"context"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"
)

func copyAssetCreators(assets []Asset, source Set) {
	byID := make(map[string]*Creator)
	add := func(assets []Asset) {
		for _, asset := range assets {
			if asset.Creator != nil {
				byID[asset.Art.ID] = asset.Creator
			}
		}
	}
	add(source.Assets)
	for _, child := range source.Members {
		add(child.Assets)
	}
	for i := range assets {
		if creator := byID[assets[i].Art.ID]; creator != nil {
			assets[i].Creator = creator
		}
	}
}

// ResolveCreators fills missing credits on explicit owner previews. Prefer one
// confirmed set read for its whole manifest. An export can also contain old or
// standalone assets; ask only for actual IDs in that export. Keep the image
// usable if its credit has been removed or the provider does not answer in time.
func (c *Client) ResolveCreators(ctx context.Context, set *Set) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	bySet := make(map[Ref][]int)
	for i, asset := range set.Assets {
		if asset.Creator == nil && asset.Set.ID > 0 {
			bySet[asset.Set] = append(bySet[asset.Set], i)
		}
	}
	var group errgroup.Group
	group.SetLimit(4)
	for ref, indices := range bySet {
		if ctx.Err() != nil {
			break
		}
		group.Go(func() error {
			source, err := c.Set(ctx, ref)
			if err == nil {
				assets := make([]Asset, len(indices))
				for i, index := range indices {
					assets[i] = set.Assets[index]
				}
				copyAssetCreators(assets, source)
				for i, index := range indices {
					set.Assets[index].Creator = assets[i].Creator
				}
			}
			return nil
		})
	}
	for i := range set.Members {
		if ctx.Err() != nil {
			break
		}
		child := &set.Members[i]
		if child.Creator.Username != "" {
			continue
		}
		group.Go(func() error {
			source, err := c.Set(ctx, child.Ref)
			if err == nil {
				child.Creator = source.Creator
				copyAssetCreators(child.Assets, source)
			}
			return nil
		})
	}
	_ = group.Wait()

	byID := make(map[string][]*Asset)
	add := func(assets []Asset) {
		for i := range assets {
			asset := &assets[i]
			if asset.Creator == nil && uuid.MatchString(asset.Art.ID) {
				byID[asset.Art.ID] = append(byID[asset.Art.ID], asset)
			}
		}
	}
	add(set.Assets)
	for _, child := range set.Members {
		add(child.Assets)
	}
	var lookups errgroup.Group
	lookups.SetLimit(4)
	for id, assets := range byID {
		if ctx.Err() != nil {
			break
		}
		lookups.Go(func() error {
			creator, ref := c.assetCreator(ctx, id)
			if creator != nil {
				for _, asset := range assets {
					asset.Creator, asset.Set = creator, ref
				}
			}
			return nil
		})
	}
	_ = lookups.Wait()
}

func (c *Client) assetCreator(ctx context.Context, id string) (*Creator, Ref) {
	body, err := c.fetch(ctx, "/assets/"+id, maxResponse)
	if err != nil {
		return nil, Ref{}
	}
	data, err := decodeEnvelope[struct {
		ID      string
		Creator Creator
		Set     struct {
			ID   int64
			Kind string
		}
	}](body)
	if err != nil || data.ID != id || data.Creator.Username == "" {
		return nil, Ref{}
	}
	kind, _ := strings.CutSuffix(data.Set.Kind, "Set")
	return &data.Creator, Ref{Kind: Kind(kind), ID: data.Set.ID}
}
