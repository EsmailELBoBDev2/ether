package resolver

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
)

type usenetRoutingKey struct{}

type usenetRouting struct {
	only, fallback bool
	first          Trace
}

func usenetOnlyConfigured(cfg config.Resolver) bool {
	return cfg.SourceAlwaysFirst && strings.EqualFold(strings.TrimSpace(cfg.SourcePreference), PreferUsenet)
}

func (r *usenetRouting) allows(rel core.Release) bool {
	return r == nil || (rel.Protocol == core.ProtocolUsenet) != r.fallback
}

func (r *usenetRouting) retry(ctx context.Context, err error) bool {
	return r != nil && !r.only && !r.fallback && err != nil && ctx.Err() == nil &&
		!errors.Is(err, context.Canceled) && !errors.Is(err, core.ErrPreparing) &&
		!errors.Is(err, core.ErrForegroundOnly) && !errors.Is(err, core.ErrMoreCandidates)
}

func (s *Service) resolve(ctx context.Context, req core.ResolveRequest, profile core.QualityProfile, q config.Quality, dec profileDecision) (*core.Resolution, error) {
	cfg := s.resolverCfg()
	if !strings.EqualFold(strings.TrimSpace(cfg.SourcePreference), PreferUsenet) ||
		(!cfg.SourceAlwaysFirst && !core.IsAutoVersionSelector(req.Prefer)) {
		return s.resolvePass(ctx, req, profile, q, dec, nil)
	}
	// A complete Usenet pass can reuse the usual discovery, early validation
	// and optimistic play paths. The fallback pass can reuse the same search
	// cache, but only admits sources the first pass did not consider.
	route := &usenetRouting{only: cfg.SourceAlwaysFirst}
	res, err := s.resolvePass(ctx, req, profile, q, dec, route)
	if res != nil || !route.retry(ctx, err) {
		return res, err
	}
	return s.resolvePass(ctx, req, profile, q, dec, &usenetRouting{fallback: true, first: route.first})
}

func routedReleases(ctx context.Context, releases []core.Release) []core.Release {
	route, _ := ctx.Value(usenetRoutingKey{}).(*usenetRouting)
	if route == nil {
		return releases
	}
	return slices.DeleteFunc(slices.Clone(expandReleaseFallbacks(releases)), func(rel core.Release) bool {
		return !route.allows(rel)
	})
}
