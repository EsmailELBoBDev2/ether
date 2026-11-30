package resolver

import (
	"context"

	"github.com/braedonsaunders/ether/internal/core"
)

func (s *Service) checkReleaseChoice(ctx context.Context, rel core.Release, data []byte) error {
	if s.releaseHealth == nil || protocolOf(rel) != core.ProtocolUsenet {
		return nil
	}
	if err := s.releaseHealth.CheckSearch(ctx, rel); err != nil {
		return err
	}
	return s.releaseHealth.CheckBlocklist(rel, data)
}

// FetchPlaybackNZB also serves playback's direct alternate path, which
// bypasses resolver ranking and validation.
func (s *Service) FetchPlaybackNZB(ctx context.Context, rel core.Release, fetch func(context.Context, core.Release) ([]byte, error)) ([]byte, error) {
	enabled := s.releaseHealth != nil && protocolOf(rel) == core.ProtocolUsenet
	if enabled {
		if err := s.releaseHealth.CheckSearch(ctx, rel); err != nil {
			return nil, err
		}
	}
	data, err := fetch(ctx, rel)
	if err == nil && enabled {
		err = s.releaseHealth.CheckBlocklist(rel, data)
		if err != nil {
			return nil, err
		}
	}
	return data, err
}
