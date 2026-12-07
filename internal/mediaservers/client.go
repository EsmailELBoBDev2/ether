package mediaservers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

const pageSize = 100

var errMissingEndpoint = errors.New("media server endpoint unavailable")

type providerIDs [3]string

var providers = [3]string{"tmdb", "imdb", "tvdb"}

type remoteItem struct {
	ID, Kind, Series     string
	IDs                  providerIDs
	Season, Episode, End int
}

type browserItem struct {
	ID, Type, SeriesID, LocationType               string
	ProviderIds                                    map[string]string
	ParentIndexNumber, IndexNumber, IndexNumberEnd *int
}

type siloItem struct {
	ID      string          `json:"content_id"`
	Type    string          `json:"type"`
	Series  string          `json:"series_id"`
	Season  *int            `json:"season_number"`
	Episode *int            `json:"episode_number"`
	TMDB    json.RawMessage `json:"tmdb_id"`
	IMDB    string          `json:"imdb_id"`
	TVDB    json.RawMessage `json:"tvdb_id"`
}

func (v siloItem) ids() providerIDs {
	return providerIDs{siloNumericID(v.TMDB), v.IMDB, siloNumericID(v.TVDB)}
}

func siloNumericID(raw json.RawMessage) string {
	id := strings.Trim(string(raw), "\"")
	if id == "null" || id == "0" {
		return ""
	}
	return id
}

func coordinate(n *int) int {
	if n == nil {
		return -1
	}
	return *n
}

type itemPage struct {
	items  []remoteItem
	more   bool
	cursor string
}

func (s *Service) read(ctx context.Context, protocol core.Protocol, base, token, path string, params url.Values, dst any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+path, nil)
	if err != nil {
		return ErrConnection
	}
	req.URL.RawQuery = params.Encode()
	req.Header.Set("Accept", "application/json")
	if protocol == "silo" {
		req.Header.Set("Authorization", "Bearer "+token)
	} else {
		req.Header.Set("X-Emby-Token", token)
	}
	res, err := s.client.Do(req)
	if err != nil {
		return ErrConnection
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case http.StatusOK:
		if err := json.NewDecoder(io.LimitReader(res.Body, 16<<20)).Decode(dst); err != nil {
			return ErrConnection
		}
		return nil
	case http.StatusUnauthorized, http.StatusForbidden:
		return ErrCredential
	case http.StatusNotFound:
		return errMissingEndpoint
	default:
		return ErrConnection
	}
}

func (s *Service) page(ctx context.Context, protocol core.Protocol, base, token, kind string, offset int, cursor string, limit int) (itemPage, error) {
	if protocol == "silo" {
		var response struct {
			Items []siloItem `json:"items"`
			Page  struct {
				More bool   `json:"has_more"`
				Next string `json:"next_cursor"`
			} `json:"page"`
		}
		q := url.Values{"type": {kind}, "limit": {number(limit)}}
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		if err := s.read(ctx, protocol, base, token, "/api/v2/catalog", q, &response); err != nil {
			return itemPage{}, err
		}
		if response.Items == nil || (response.Page.More && (response.Page.Next == "" || len(response.Items) == 0)) {
			return itemPage{}, ErrConnection
		}
		out := itemPage{more: response.Page.More, cursor: response.Page.Next}
		for _, v := range response.Items {
			if v.ID == "" {
				return itemPage{}, ErrConnection
			}
			if v.Type != kind {
				continue
			}
			out.items = append(out.items, remoteItem{ID: v.ID, Kind: v.Type, Series: v.Series, IDs: v.ids(), Season: coordinate(v.Season), Episode: coordinate(v.Episode), End: -1})
		}
		return out, nil
	}
	q := url.Values{"Recursive": {"true"}, "IncludeItemTypes": {"Movie,Series,Episode"}, "Fields": {"ProviderIds"},
		"StartIndex": {number(offset)}, "Limit": {number(limit)}, "EnableImages": {"false"}, "EnableUserData": {"false"},
		"EnableTotalRecordCount": {"true"}, "SortBy": {"DateCreated,SortName"}, "SortOrder": {"Ascending"}}
	var response struct {
		Items            []browserItem
		TotalRecordCount *int
	}
	err := s.read(ctx, protocol, base, token, "/Items", q, &response)
	if errors.Is(err, errMissingEndpoint) && protocol == "emby" && !strings.HasSuffix(strings.ToLower(base), "/emby") {
		err = s.read(ctx, protocol, base, token, "/emby/Items", q, &response)
	}
	if err != nil {
		return itemPage{}, err
	}
	if response.Items == nil || (len(response.Items) == 0 && response.TotalRecordCount != nil && offset < *response.TotalRecordCount) {
		return itemPage{}, ErrConnection
	}
	count := len(response.Items)
	out := itemPage{more: count == limit, cursor: number(offset + count)}
	if response.TotalRecordCount != nil {
		out.more = offset+count < *response.TotalRecordCount
	}
	for _, v := range response.Items {
		if v.ID == "" {
			return itemPage{}, ErrConnection
		}
		if strings.EqualFold(v.LocationType, "Virtual") {
			continue
		}
		item := remoteItem{ID: v.ID, Kind: strings.ToLower(v.Type), Series: v.SeriesID, Season: coordinate(v.ParentIndexNumber), Episode: coordinate(v.IndexNumber), End: coordinate(v.IndexNumberEnd)}
		for provider, value := range v.ProviderIds {
			for i, name := range providers {
				if strings.EqualFold(provider, name) {
					item.IDs[i] = value
				}
			}
		}
		out.items = append(out.items, item)
	}
	return out, nil
}

type credential struct {
	Username string
	Token    string
}

func (s *Service) withCredential(ctx context.Context, protocol core.Protocol, base, stored string, fn func(string) error) error {
	var c credential
	if err := json.Unmarshal([]byte(stored), &c); err != nil {
		return ErrCredential
	}
	if c.Username == "" {
		return fn(c.Token)
	}

	payload, err := json.Marshal(map[string]string{"username": c.Username, "password": c.Token})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/api/v2/auth/login", bytes.NewReader(payload))
	if err != nil {
		return ErrConnection
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Silo-Client", "Ether")
	req.Header.Set("X-Silo-Device-Id", "ether-media-server-sync")
	res, err := s.client.Do(req)
	if err != nil {
		return ErrConnection
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusForbidden {
		return ErrCredential
	}
	if res.StatusCode != http.StatusOK {
		return ErrConnection
	}
	var grant struct {
		Token string `json:"access_token"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&grant); err != nil || grant.Token == "" {
		return ErrCredential
	}
	defer s.siloLogout(ctx, base, grant.Token)
	return fn(grant.Token)
}

func (s *Service) siloLogout(ctx context.Context, base, token string) {
	if ctx.Err() != nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/api/v2/auth/logout", nil)
	if err != nil {
		return
	}
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := s.client.Do(req)
	if err == nil {
		_ = res.Body.Close()
	}
}
