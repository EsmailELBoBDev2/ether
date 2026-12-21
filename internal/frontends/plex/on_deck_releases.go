package plex

import (
	"context"

	"github.com/braedonsaunders/ether/internal/frontend"
)

func (s *Server) withOnDeckReleasePage(ctx context.Context, pr *Request, items []frontend.Title) context.Context {
	pre, ok := s.svc().variants.(interface {
		WithOnDeckReleasePage(context.Context, []frontend.Title) context.Context
	})
	if !ok || pr.User == nil || len(items) < 2 {
		return ctx
	}
	now := s.now()
	var playable []frontend.Title
	for _, title := range items {
		if (title.Type != frontend.TypeMovie && title.Type != frontend.TypeEpisode) ||
			s.isExpKindKey(title.Key) || !s.host.FutureRelease(ctx, title, now).IsZero() {
			continue
		}
		caps := s.clientCapsForKey(pr, title.Key)
		if caps.Protocol == "plex" && !caps.Download {
			playable = append(playable, title)
		}
	}
	return pre.WithOnDeckReleasePage(ctx, playable)
}
