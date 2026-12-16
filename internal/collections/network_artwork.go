package collections

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/lru"
	"github.com/braedonsaunders/ether/internal/reqmemo"
)

type networkBrand struct {
	id    int
	color string
}

var networkBrands = map[string]networkBrand{
	"netflix":     {213, "#e50914"},  // Netflix Brand Site, netflix.com/brand
	"hulu":        {453, "#1ce783"},  // Hulu Press, press.hulu.com
	"disney+":     {2739, "#02d6e8"}, // Disney+ brand identity, disneyplus.com
	"apple tv+":   {2552, "#000000"}, // Apple TV identity, apple.com/apple-tv
	"paramount+":  {4330, "#0064ff"}, // Paramount+ brand identity, paramountplus.com
	"prime video": {1024, "#00a8e1"}, // Prime Video brand assets, amazon.com/primevideo
	"hbo max":     {3186, "#002be7"}, // HBO Max brand identity, hbomax.com
	"peacock":     {3353, "#000000"}, // Peacock brand identity, peacocktv.com
	"starz":       {318, "#000000"},  // STARZ brand identity, starz.com
	"amc+":        {4661, "#00e5ff"}, // AMC+ brand identity, amcplus.com
}

type networkArtworkIndex interface {
	NetworkArtwork(context.Context, string) (int, string, error)
}

type networkWordmarkClient interface {
	NetworkWordmark(context.Context, int) (string, error)
	ImageURL(string, string) string
	HasKey() bool
}

type networkArtworkEntry struct {
	path    string
	retryAt time.Time
}

type networkArtworkCache struct {
	mu      sync.Mutex
	results *lru.Cache[string, networkArtworkEntry]
	pending map[string]bool
}

func networkArtworkName(name string) string {
	name = strings.ToLower(strings.TrimSpace(name))
	for canonical, aliases := range networkAliases {
		for _, alias := range aliases {
			if strings.EqualFold(alias, name) {
				return canonical
			}
		}
	}
	return name
}

// NetworkCardArtwork returns the current image and optionally starts a lookup
// for a visible network. Both the catalogue read and the TMDB fallback run in
// the background. TMDB owns the durable response cache for its fallback.
func (s *Service) NetworkCardArtwork(ctx context.Context, name string, start bool) core.NetworkCardArtwork {
	label := strings.ToLower(strings.TrimSpace(name))
	name = networkArtworkName(label)
	result := core.NetworkCardArtwork{LogoPath: networkLogos[label], BrandColor: networkBrands[name].color}
	if result.BrandColor == "" {
		result.BrandColor = "#222222"
	}
	if s.homeNetworkNames != nil {
		for _, raw := range s.homeNetworkNames() {
			configured, logo, _ := strings.Cut(raw, "|")
			if strings.EqualFold(strings.TrimSpace(configured), label) {
				if logo = strings.TrimSpace(logo); networkLogoPath.MatchString(logo) {
					result.LogoPath = logo
					return s.networkArtworkURL(result)
				}
				break
			}
		}
	}
	path, _ := reqmemo.Do(ctx, "network-wordmark:"+name, func() (string, error) {
		cache := &s.networkArtwork
		cache.mu.Lock()
		defer cache.mu.Unlock()
		if cache.results != nil {
			entry, _ := cache.results.Get(name)
			return entry.path, nil
		}
		return "", nil
	})
	if start {
		s.queueNetworkArtwork(name)
	}
	if path != "" {
		result.LogoPath, result.LogoIsWordmark = path, true
	}
	return s.networkArtworkURL(result)
}

func (s *Service) networkArtworkURL(art core.NetworkCardArtwork) core.NetworkCardArtwork {
	if tmdb, ok := s.opts.tmdb.(networkWordmarkClient); ok && art.LogoPath != "" {
		art.LogoURL = tmdb.ImageURL(art.LogoPath, "original")
	}
	return art
}

func (s *Service) queueNetworkArtwork(name string) {
	cache := &s.networkArtwork
	cache.mu.Lock()
	if cache.results == nil {
		cache.results = lru.New(lru.Options[string, networkArtworkEntry]{MaxEntries: 2048})
		cache.pending = make(map[string]bool)
	}
	entry, _ := cache.results.Get(name)
	if cache.pending[name] || len(cache.pending) >= 128 || time.Now().Before(entry.retryAt) {
		cache.mu.Unlock()
		return
	}
	cache.pending[name] = true
	cache.mu.Unlock()
	if s.background.Start(func(ctx context.Context) {
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		path, err := s.resolveNetworkArtwork(ctx, name)
		retry := 10 * time.Minute
		if err != nil || path == "" {
			retry = time.Minute
			path = entry.path
		}
		cache.mu.Lock()
		cache.results.Add(name, networkArtworkEntry{path: path, retryAt: time.Now().Add(retry)})
		delete(cache.pending, name)
		cache.mu.Unlock()
	}) {
		return
	}
	cache.mu.Lock()
	delete(cache.pending, name)
	cache.mu.Unlock()
}

func (s *Service) resolveNetworkArtwork(ctx context.Context, name string) (string, error) {
	var id int
	if index, ok := s.cat.(networkArtworkIndex); ok {
		for _, label := range append([]string{name}, networkAliases[name]...) {
			found, path, err := index.NetworkArtwork(ctx, strings.ToLower(label))
			if err != nil || path != "" {
				return path, err
			}
			if id == 0 {
				id = found
			}
		}
	}
	if id == 0 {
		id = networkBrands[name].id
	}
	if id == 0 {
		for _, network := range knownNetworks {
			if networkArtworkName(network.Name) == name {
				id = int(network.ID)
				break
			}
		}
	}
	if tmdb, ok := s.opts.tmdb.(networkWordmarkClient); ok && id > 0 && tmdb.HasKey() {
		return tmdb.NetworkWordmark(ctx, id)
	}
	return "", nil
}

func applyNetworkArtwork(card *core.Collection, art core.NetworkCardArtwork) {
	card.BrandColor, card.LogoIsWordmark = art.BrandColor, art.LogoIsWordmark
	if art.LogoPath != "" {
		if card.Key.IsHomeNetwork() && art.LogoIsWordmark {
			card.NetworkFallbackLogo = card.LogoPath
		}
		card.LogoPath, card.PosterPath = art.LogoPath, art.LogoPath
	}
}

func networkCollectionName(spec core.CollectionSpec) string {
	if strings.HasPrefix(spec.TemplateID, "network-") {
		return spec.Name
	}
	if len(spec.Rules) == 1 && spec.Rules[0].Field == "tmdbNetwork" && spec.Rules[0].Op == "is" {
		rule := spec.Rules[0]
		var id int64
		if json.Unmarshal(rule.Value, &id) == nil {
			if name, ok := networkByID(id); ok {
				return name
			}
		}
		if rule.Label != "" {
			return rule.Label
		}
		return spec.Name
	}
	return ""
}
