package plex

import (
	"context"
	"net/http"
	"time"

	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/frontend/kit/reqmemo"
	"github.com/braedonsaunders/ether/internal/frontend/kit/responseexpiry"
)

type homeProgressKey struct{}

var homeFallbackWorkers = make(chan struct{}, 3)

func publishHomeRows(ctx context.Context, b homeBuild) {
	if publish, ok := ctx.Value(homeProgressKey{}).(func(homeBuild)); ok {
		publish(b)
	}
}

func (s *Server) serveManagedHome(w http.ResponseWriter, r *http.Request, route, key string, hard homeStamp, soft string, rev frontend.HomeRevision, build homeBuildFunc, live bool) {
	ctx := r.Context()
	pr := FromContext(ctx)
	c := s.homeCache()
	cutoff, stop := frontend.HomeResponseCutoff(ctx)
	defer stop()
	var started, observed *homeFlight
	expired := false
	for {
		now := time.Now()
		c.mu.Lock()
		e := c.entries[key]
		match := e != nil && e.hard.matches(hard, e.pluginItems)
		if e != nil && e.flight != nil && e.flight.updated != nil && e.flight.hard != hard {
			e.flight.cancel()
			match = false
		}
		valid := match && !e.pending && responseexpiry.Valid(e.until, s.now())
		if valid && len(e.checks) != 0 {
			c.mu.Unlock()
			valid = e.checks.Valid(ctx)
			c.mu.Lock()
			if c.entries[key] != e {
				c.mu.Unlock()
				continue
			}
			valid = valid && responseexpiry.Valid(e.until, s.now())
		}
		if live && started == nil && observed == nil && (e == nil || e.flight == nil) {
			valid = false
		}
		stale := !valid || e.soft != soft || now.Sub(e.builtAt) >= homeRefreshAfter ||
			e.outcome == homeProvisional && now.Sub(e.builtAt) >= homeProvisionalRefresh
		head := r.Method == http.MethodHead
		if !head && !expired && started == nil && stale && (e == nil || e.flight == nil) &&
			(!match || now.Sub(e.failedAt) >= homeProvisionalRefresh) {
			if !valid {
				var progress *homeEntry
				if match {
					progress = e.progress
				}
				if e == nil && len(c.entries) >= homeCacheMaxEntries {
					var victim *homeEntry
					for _, candidate := range c.entries {
						if candidate.flight == nil && (victim == nil || candidate.usedAt.Before(victim.usedAt)) {
							victim = candidate
						}
					}
					if victim == nil {
						c.mu.Unlock()
						s.writeManagedHomePartial(w, r, nil)
						return
					}
					c.bytes -= victim.size
					delete(c.entries, victim.key)
				}
				if e != nil {
					c.bytes -= e.size
				}
				e = &homeEntry{key: key, route: route, hard: hard, soft: soft, pending: true, usedAt: now, progress: progress}
				c.entries[key] = e
				match = true
			}
			c.generation++
			parent, cancel := context.WithCancel(s.ctx)
			started = &homeFlight{hard: hard, cancel: cancel, updated: make(chan struct{})}
			e.flight, e.queued = started, false
			needFallback := !valid && e.progress == nil
			tmpl, prc := detachedTemplate(r, pr)
			input := homeEntry{key: key, route: route, hard: hard, soft: soft, generation: c.generation,
				scope: frontend.SectionHubScopeFrom(ctx), smallHost: frontend.SmallHostHomeRead(ctx),
				build: build, tmpl: tmpl, pr: prc, flight: started}
			e.tmpl, e.pr, e.build, e.scope = tmpl, prc, build, input.scope
			c.mu.Unlock()
			go s.buildManagedHome(parent, input, rev)
			// Only the request that admitted a cold build computes the short
			// fallback. Other requests can read its result or the full progress.
			if needFallback {
				select {
				case homeFallbackWorkers <- struct{}{}:
					go func() {
						defer func() { <-homeFallbackWorkers }()
						s.buildManagedFallback(r, input, rev)
					}()
				default:
				}
			}
			continue
		}
		if valid {
			e.usedAt = now
			c.mu.Unlock()
			s.writeManagedHome(w, r, e)
			return
		}
		if head {
			c.mu.Unlock()
			s.writeHomeHead(w, r)
			return
		}
		var progress *homeEntry
		var updated <-chan struct{}
		if e != nil {
			if e.flight != nil {
				observed, updated = e.flight, e.flight.updated
			}
			if match && e.progress != nil && e.progress.hard.matches(hard, e.progress.pluginItems) {
				progress = e.progress
			}
		}
		var buildErr error
		if started != nil {
			buildErr = started.err
		} else if observed != nil && observed.hard == hard {
			buildErr = observed.err
		}
		c.mu.Unlock()
		if progress != nil && responseexpiry.Valid(progress.until, s.now()) && progress.checks.Valid(ctx) {
			s.writeManagedHomePartial(w, r, progress)
			return
		}
		if buildErr != nil {
			writePluginShelfError(w, buildErr)
			return
		}
		if expired || updated == nil {
			s.writeManagedHomePartial(w, r, nil)
			return
		}
		select {
		case <-updated:
		case <-cutoff:
			expired = true
		case <-ctx.Done():
			return
		}
	}
}

func (s *Server) writeManagedHome(w http.ResponseWriter, r *http.Request, page *homeEntry) {
	publishHomePartial(r, page.body)
	s.writeBody(w, r, http.StatusOK, page.body, page.gz, page.offset, page.total)
	if r.Method == http.MethodGet && r.Context().Err() == nil {
		pr := FromContext(r.Context())
		s.recordCompactImpressions(pr, s.hubContext(pr, page.section), page.impressions)
		s.warmKey(r.Context(), pr, page.warm)
	}
}

func (s *Server) writeManagedHomePartial(w http.ResponseWriter, r *http.Request, page *homeEntry) {
	w.Header().Set("Cache-Control", "no-store")
	if page == nil {
		WritePartialHome(w, r, nil)
		return
	}
	pr := FromContext(r.Context())
	publishHomePartial(r, page.body)
	writePartialHomeFormat(w, r, page.body, pr.Format)
	if r.Context().Err() == nil {
		s.recordCompactImpressions(pr, s.hubContext(pr, page.section), page.impressions)
	}
}

func (s *Server) buildManagedFallback(r *http.Request, input homeEntry, rev frontend.HomeRevision) {
	// The flight owns its Request copy. The foreground takes another copy so
	// optional variant failures cannot modify the background request state.
	pr := input.pr
	ctx, expiry, _ := s.getHost().TrackBrowseExpiry(withSectionHubGateRevision(withRequest(r.Context(), &pr), rev))
	r = r.WithContext(ctx)
	b := s.buildHomeScreen(r, input.build)
	input.until, input.checks = expiry.Until(), expiry.Checks()
	s.saveManagedProgress(r, input, b, true)
}

func (s *Server) saveManagedProgress(r *http.Request, input homeEntry, b homeBuild, fallback bool) {
	ctx := r.Context()
	if b.mc == nil || ctx.Err() != nil {
		return
	}
	// Until plugin participation is known, require the plugin stamp too.
	b.pluginItems = true
	body, err := s.encodeResponse(r, b.mc)
	if err != nil || len(body) > homeCacheMaxBytes/homeCacheMaxEntries {
		return
	}
	input.body, input.section = body, b.section
	input.impressions = s.impressionHubs(ctx, FromContext(ctx), b.mc.Hub, b.served)
	flight := input.flight
	input.pluginItems, input.flight = true, nil
	c := s.homeCache()
	c.mu.Lock()
	defer c.mu.Unlock()
	if current := c.entries[input.key]; current != nil && current.flight != nil &&
		current.flight == flight && ctx.Err() == nil &&
		(!fallback || current.progress == nil) {
		current.progress = &input
		notifyHomeFlight(current.flight)
	}
}

func notifyHomeFlight(f *homeFlight) {
	close(f.updated)
	f.updated = make(chan struct{})
}

func (s *Server) buildManagedHome(parent context.Context, input homeEntry, rev frontend.HomeRevision) {
	c := s.homeCache()
	f := input.flight
	defer func() {
		f.cancel()
		c.mu.Lock()
		defer c.mu.Unlock()
		if e := c.entries[input.key]; e != nil && e.flight == f {
			e.flight = nil
			if e.generation != input.generation {
				e.failedAt = time.Now()
			}
		}
		close(f.updated)
	}()
	ctx, finish, admitted := frontend.StartHomeBuild(parent, func(row string) {
		s.log.Warn("Home took too long to build", "route", input.route, "row", row)
	})
	if !admitted {
		return
	}
	defer finish()
	pr := input.pr
	ctx = reqmemo.With(frontend.WithSectionHubScope(withRequest(ctx, &pr), input.scope))
	if s.plexMetaOn() {
		ctx = frontend.WithPlexSaferRating(ctx)
	}
	ctx = withFullHomeRowBudget(ctx)
	ctx, expiry, cacheable := s.getHost().TrackBrowseExpiry(withSectionHubGateRevision(ctx, rev))
	ctx = context.WithValue(ctx, homeProgressKey{}, func(b homeBuild) {
		snapshot := input
		snapshot.until, snapshot.checks = expiry.Until(), expiry.Checks()
		s.saveManagedProgress(input.tmpl.WithContext(ctx), snapshot, b, false)
	})
	r := input.tmpl.WithContext(ctx)
	b := s.buildHomeScreen(r, input.build)
	input.until, input.checks = expiry.Until(), expiry.Checks()
	if b.err != nil {
		c.mu.Lock()
		f.err = b.err
		c.mu.Unlock()
	}
	if b.err != nil || b.skipCache || b.outcome == homeFailed || pr.versionErr != nil || !cacheable || ctx.Err() != nil {
		s.saveManagedProgress(r, input, b, false)
		return
	}
	entry, err := s.prepareHomeEntry(r, b, input)
	if err != nil {
		s.log.Error("encode response", "path", r.URL.Path, "err", err)
		return
	}
	s.collectHomeEntryFacts(r, b, entry)
	s.storeHome(ctx, entry)
}
