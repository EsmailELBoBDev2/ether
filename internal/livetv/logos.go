package livetv

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"

	"github.com/braedonsaunders/ether/internal/egress"
	"github.com/braedonsaunders/ether/internal/ramcache"
	"github.com/braedonsaunders/ether/internal/safefetch"
)

func logoName(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return unicode.ToLower(r)
		}
		return -1
	}, s)
}

// matchLogos is called on the import path, never while serving the guide.
// The owner supplies the index; Ether ships none. A failed index leaves the
// channels intact and the existing name fallback remains available.
func (s *Service) matchLogos(ctx context.Context, cs []Channel) *channelLogoIndex {
	idx := s.readLogoIndex(ctx)
	if idx != nil {
		for i := range cs {
			if cs[i].Logo == "" {
				cs[i].Logo = idx.entries[logoName(cs[i].Name)].url
				cs[i].LogoMatched = cs[i].Logo != ""
			}
		}
	}
	return idx
}

type channelLogoEntry struct{ name, url string }
type channelLogoIndex struct {
	request  uint64
	config   [32]byte
	until    time.Time
	cost     int64
	entries  map[string]channelLogoEntry
	revision string
}

func (idx *channelLogoIndex) exact(name string) string {
	if idx == nil {
		return ""
	}
	e := idx.entries[logoName(name)]
	if !strings.EqualFold(strings.TrimSpace(e.name), strings.TrimSpace(name)) {
		return ""
	}
	return e.url
}

func (s *Service) readLogoIndex(ctx context.Context) *channelLogoIndex {
	if s.o.LogoIndexURL == nil {
		return nil
	}
	raw := strings.TrimSpace(s.o.LogoIndexURL())
	if raw == "" {
		return nil
	}
	idx := s.loadLogoIndex(ctx, raw)
	if idx != nil && !s.currentLogoConfig(idx) {
		return nil
	}
	return idx
}

// A single immutable review index per server, charged to the shared byte
// limit. Keep imports fresh. Eviction or expiry simply rechecks the content
// revision on the next page, so changed artwork needs a new preview.
func (s *Service) currentLogoConfig(idx *channelLogoIndex) bool {
	return s.o.LogoIndexURL != nil && idx.config == sha256.Sum256([]byte(strings.TrimSpace(s.o.LogoIndexURL())))
}

func (s *Service) reviewLogoIndex(ctx context.Context) *channelLogoIndex {
	s.reviewStarted.Store(true)
	if s.o.LogoIndexURL == nil {
		return nil
	}
	raw := strings.TrimSpace(s.o.LogoIndexURL())
	if raw == "" {
		return nil
	}
	digest := sha256.Sum256([]byte(raw))
	fallback := func() *channelLogoIndex {
		// A transient outage must not clear another rule's working artwork.
		if last := s.tidyArt.Load(); last != nil && last.config == digest {
			return last
		}
		return nil
	}
	cache := s.o.ReviewCache
	if cache == nil {
		if idx := s.loadLogoIndex(ctx, raw); idx != nil {
			return idx
		}
		return fallback()
	}
	s.reviewLogoMu.Lock()
	defer s.reviewLogoMu.Unlock()
	key := ramcache.Key{Kind: ramcache.LiveLogoIndex, ID: fmt.Sprintf("%p", s)}
	if hit, ok := cache.Get(key).(*channelLogoIndex); ok && hit.config == digest && time.Now().Before(hit.until) {
		return hit
	}
	idx := s.loadLogoIndex(ctx, raw)
	if idx == nil || !s.currentLogoConfig(idx) {
		return fallback()
	}
	s.cacheReviewIndex(idx)
	return idx
}

// Hold reviewLogoMu while replacing the shared review entry. Imports
// publish the same index they install for viewers, even within the TTL.
func (s *Service) cacheReviewIndex(idx *channelLogoIndex) {
	s.logoPublished = idx.request
	cache := s.o.ReviewCache
	if cache == nil {
		return
	}
	key := ramcache.Key{Kind: ramcache.LiveLogoIndex, ID: fmt.Sprintf("%p", s)}
	const ttl = 5 * time.Minute
	entry := *idx
	entry.until = time.Now().Add(ttl)
	cache.Put(key, &entry, idx.cost)
	if cache.Has(key) {
		// Capture only the deadline, never pin an evicted map in a timer.
		until := entry.until
		time.AfterFunc(ttl, func() {
			if current, ok := cache.Get(key).(*channelLogoIndex); ok && current.until == until {
				cache.Remove(key)
			}
		})
	}
}

func (s *Service) loadLogoIndex(ctx context.Context, raw string) *channelLogoIndex {
	request := s.logoRequest.Add(1)
	data, err := s.fetchLogoIndex(ctx, raw)
	if err != nil {
		return nil
	}
	var entries []struct {
		Name    string `json:"name"`
		Logo    string `json:"logo"`
		URL     string `json:"url"`
		Channel string `json:"channel"`
	}
	if json.Unmarshal(data, &entries) != nil {
		return nil
	}
	idx := &channelLogoIndex{request: request, config: sha256.Sum256([]byte(raw)), entries: make(map[string]channelLogoEntry), revision: fmt.Sprintf("%x", sha256.Sum256(data))}
	for _, entry := range entries {
		name := entry.Name
		if name == "" {
			name = entry.Channel
		}
		key := logoName(name)
		logo := entry.Logo
		if logo == "" {
			logo = entry.URL
		}
		if key == "" || !validHTTP(logo) {
			continue
		}
		if prior, ok := idx.entries[key]; ok && prior.url != logo {
			idx.entries[key] = channelLogoEntry{}
			continue
		}
		idx.entries[key] = channelLogoEntry{name, logo}
	}
	idx.cost = 512 + int64(len(data))*2 + int64(len(idx.entries))*160
	return idx
}

// fetchLogoIndex downloads the owner's logo index (8 MiB at most) through
// the guarded client: public addresses only, no referrer.
func (s *Service) fetchLogoIndex(ctx context.Context, raw string) ([]byte, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, errors.New("livetv: invalid logo index URL")
	}
	client := s.o.LogoHTTP
	if client == nil {
		client = (&safefetch.Guard{}).Client(egress.Client(egress.CapLiveTV, 20*time.Second))
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("livetv: logo index from %s: download failed", u.Host)
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return nil, fmt.Errorf("livetv: logo index from %s: HTTP %d", u.Host, resp.StatusCode)
	}
	const limit = 8 << 20
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || len(data) > limit {
		return nil, fmt.Errorf("livetv: logo index from %s is unreadable or too large", u.Host)
	}
	return data, nil
}
