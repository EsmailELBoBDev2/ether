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

func publishHomeRows(ctx context.Context, b homeBuild) {
	if publish, ok := ctx.Value(homeProgressKey{}).(func(homeBuild)); ok {
		publish(b)
	}
}

func (s *Server) homeFirstPaintBudget() time.Duration {
	if s.d.HomeFirstPaintBudget > 0 {
		return s.d.HomeFirstPaintBudget
	}
	return frontend.HomeFirstPaintBudget
}

func (s *Server) serveManagedHome(w http.ResponseWriter, r *http.Request, route, key string, hard homeStamp, soft string, rev frontend.HomeRevision, build homeBuildFunc, live bool) {
	ctx := r.Context()
	pr := FromContext(ctx)
	c := s.homeCache()
	cutoff, stop := frontend.HomeResponseCutoff(ctx)
	defer stop()
	// Continue waiting for the first rows past the ordinary partial cutoff.
	deadline := time.Now().Add(s.homeFirstPaintBudget())
	done := ctx.Done()
	if requestDeadline, ok := ctx.Deadline(); done != nil && ok && requestDeadline.Before(deadline) {
		deadline = requestDeadline
	}
	firstPaint := time.NewTimer(time.Until(deadline) - 100*time.Millisecond)
	defer firstPaint.Stop()
	var started, observed *homeFlight
	expired, firstPaintExpired := false, false
	for {
		now := time.Now()
		c.mu.Lock()
		e := c.entries[key]
		match := e != nil && e.hard.matches(hard, e.pluginItems)
		if e != nil && e.flight != nil && e.flight.updated != nil && !e.flight.hard.matches(hard, true) {
			e.flight.cancel()
		}
		valid := match && !e.pending && responseexpiry.Valid(e.until, s.now())
		head := r.Method == http.MethodHead
		serveStale := !head && !live && !match && e.canServeStale(hard, now, s.now())
		if (valid || serveStale) && len(e.checks) != 0 {
			c.mu.Unlock()
			current := e.checks.Valid(ctx)
			c.mu.Lock()
			if c.entries[key] != e {
				c.mu.Unlock()
				continue
			}
			valid = valid && current && responseexpiry.Valid(e.until, s.now())
			serveStale = serveStale && current && e.canServeStale(hard, time.Now(), s.now())
		}
		if live && started == nil && observed == nil && (e == nil || e.flight == nil) {
			valid = false
		}
		stale := !valid || e.cutShort || e.soft != soft || hard.volatileKindSync && e.pluginItems && e.hard.kindSync != hard.kindSync || now.Sub(e.builtAt) >= homeRefreshAfter ||
			e.outcome == homeProvisional && now.Sub(e.builtAt) >= homeProvisionalRefresh
		if !head && valid && stale && e.outcome == homeEmpty {
			valid = false
		}
		joined := observed != nil && observed.updated != nil && observed.hard.matches(hard, true)
		if !c.closing && !head && !firstPaintExpired && ctx.Err() == nil && started == nil && !joined && stale && (e == nil || e.flight == nil) &&
			(!match || !valid && e.progress == nil || now.Sub(e.failedAt) >= homeProvisionalRefresh) {
			var previous *homeEntry
			if serveStale {
				previous = e
			}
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
						available := c.flightFinished
						c.mu.Unlock()
						select {
						case <-available:
							continue
						case <-firstPaint.C:
							writeHomeUnavailable(w)
						case <-ctx.Done():
							writeHomeUnavailable(w)
						}
						return
					}
					c.bytes -= victim.size
					c.dropProgress(victim)
					delete(c.entries, victim.key)
				}
				if e != nil {
					c.bytes -= e.size
					if progress == nil {
						c.dropProgress(e)
					}
				}
				e = &homeEntry{key: key, route: route, hard: hard, soft: soft, pending: true, usedAt: now, progress: progress}
				c.entries[key] = e
			}
			c.generation++
			parent, cancel := context.WithCancel(s.ctx)
			started = &homeFlight{hard: hard, cancel: cancel, updated: make(chan struct{})}
			e.flight, e.queued = started, false
			tmpl, prc := detachedTemplate(r, pr)
			input := homeEntry{key: key, route: route, hard: hard, soft: soft, generation: c.generation,
				scope: frontend.SectionHubScopeFrom(ctx), smallHost: frontend.SmallHostHomeRead(ctx),
				build: build, tmpl: tmpl, pr: prc, flight: started}
			e.tmpl, e.pr, e.build, e.scope = tmpl, prc, build, input.scope
			c.work.Add(1)
			c.activity.Add()
			retryCutShort := !valid
			go func() {
				defer c.work.Done()
				defer c.activity.Done()
				s.buildManagedHome(parent, input, rev, retryCutShort)
			}()
			c.mu.Unlock()
			if previous != nil {
				w.Header().Set("Cache-Control", "no-store")
				s.writeManagedHome(w, r, previous)
				return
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
			e.usedAt = now
			if e.flight != nil {
				observed, updated = e.flight, e.flight.updated
				if updated == nil {
					updated = c.flightFinished
				}
			}
			if match && e.progress != nil && e.progress.hard.matches(hard, e.progress.pluginItems) {
				progress = e.progress
			}
		}
		var buildErr error
		var result *homeEntry
		if started != nil {
			buildErr, result = started.err, started.result
		} else if observed != nil && observed.hard.matches(hard, true) {
			buildErr, result = observed.err, observed.result
		}
		c.mu.Unlock()
		if result != nil && responseexpiry.Valid(result.until, s.now()) && result.checks.Valid(ctx) {
			s.writeManagedHome(w, r, result)
			return
		}
		if progress != nil && responseexpiry.Valid(progress.until, s.now()) && progress.checks.Valid(ctx) {
			publishHomePartial(r, progress.body)
			if expired || firstPaintExpired || updated == nil || progress.pluginPartial || ctx.Err() != nil {
				s.writeManagedHomePartial(w, r, progress)
				return
			}
		}
		if buildErr != nil && updated == nil {
			writePluginShelfError(w, buildErr)
			return
		}
		if firstPaintExpired || updated == nil || ctx.Err() != nil {
			writeHomeUnavailable(w)
			return
		}
		select {
		case <-updated:
		case <-cutoff:
			expired = true
			cutoff = nil
		case <-firstPaint.C:
			firstPaintExpired = true
		case <-done:
			// Recheck progress in case a row was published as the request expired.
			firstPaintExpired = true
		}
	}
}

func (s *Server) writeManagedHome(w http.ResponseWriter, r *http.Request, page *homeEntry) {
	if page.cutShort {
		markHomePartial(w)
	}
	publishHomePartial(r, page.body)
	s.writeBody(w, r, http.StatusOK, page.body, page.gz, page.offset, page.total)
	if r.Method == http.MethodGet && r.Context().Err() == nil {
		pr := FromContext(r.Context())
		s.recordCompactImpressions(pr, s.hubContext(pr, page.section), page.impressions)
		s.warmKey(r.Context(), pr, page.warm)
	}
}

func (s *Server) writeManagedHomePartial(w http.ResponseWriter, r *http.Request, page *homeEntry) {
	markHomePartial(w)
	pr := FromContext(r.Context())
	publishHomePartial(r, page.body)
	writePartialHomeFormat(w, r, page.body, pr.Format)
	if r.Context().Err() == nil {
		s.recordCompactImpressions(pr, s.hubContext(pr, page.section), page.impressions)
	}
}

func writeHomeUnavailable(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Retry-After", "1")
	writeHTTPError(w, http.StatusServiceUnavailable)
}

func (s *Server) saveManagedProgress(r *http.Request, input homeEntry, b homeBuild) {
	ctx := r.Context()
	if b.mc == nil || len(b.mc.Hub) == 0 || ctx.Err() != nil {
		return
	}
	flight := input.flight
	c := s.homeCache()
	body, err := s.encodeResponse(r, b.mc)
	if err != nil || len(body) > homeCacheMaxBytes/8 {
		return
	}
	input.body, input.section, input.pluginPartial = body, b.section, b.pluginPartial
	input.size = int64(2*len(body) + 2048)
	input.impressions = s.impressionHubs(FromContext(ctx), b.mc.Hub, b.served)
	// Until plugin participation is known, require the plugin stamp too.
	input.pluginItems, input.flight = true, nil
	c.mu.Lock()
	defer c.mu.Unlock()
	current := c.entries[input.key]
	if current == nil || current.flight != flight || ctx.Err() != nil ||
		current.generation == input.generation && !current.pending {
		return
	}
	replaced := int64(0)
	if current.progress != nil {
		replaced = current.progress.size
	}
	for c.progressBytes-replaced+input.size > homeProgressMaxBytes {
		var victim *homeEntry
		for _, e := range c.entries {
			if e != current && e.flight == nil && e.progress != nil && (victim == nil || e.usedAt.Before(victim.usedAt)) {
				victim = e
			}
		}
		if victim == nil {
			return
		}
		c.dropProgress(victim)
	}
	c.progressBytes += input.size - replaced
	current.progress = &input
	notifyHomeFlight(flight)
}

// dropProgress runs under the home cache lock.
func (c *homeCache) dropProgress(e *homeEntry) {
	if e.progress != nil {
		c.progressBytes -= e.progress.size
		e.progress = nil
	}
}

// notifyFlightFinished runs with the cache lock held.
func (c *homeCache) notifyFlightFinished() {
	close(c.flightFinished)
	c.flightFinished = make(chan struct{})
}

func notifyHomeFlight(f *homeFlight) {
	close(f.updated)
	f.updated = make(chan struct{})
}

func (s *Server) buildManagedHome(parent context.Context, input homeEntry, rev frontend.HomeRevision, retryCutShort bool) {
	c := s.homeCache()
	f := input.flight
	defer func() {
		failed := parent.Err() == nil
		if err := recover(); err != nil {
			s.log.Error("Home build failed", "route", input.route, "error", err)
		}
		f.cancel()
		c.mu.Lock()
		defer c.mu.Unlock()
		if e := c.entries[input.key]; e != nil && e.flight == f {
			e.flight = nil
			if failed && e.generation != input.generation {
				e.failedAt = time.Now()
			}
		}
		close(f.updated)
		c.notifyFlightFinished()
	}()
	ctx, finish, admitted := frontend.StartHomeBuild(parent, func(row string) {
		s.log.Warn("Home took too long to build", "route", input.route, "row", row, "problem", "home-build-timeout")
	})
	if !admitted {
		return
	}
	defer finish()
	// The GET that produced the cut can fund one follow-up within its
	// existing worker slot and ceiling. Subsequent retries need a new GET.
	if s.publishManagedHome(ctx, input, rev) && retryCutShort && ctx.Err() == nil {
		s.publishManagedHome(ctx, input, rev)
	}
}

// publishManagedHome returns whether it stored a cut-short plugin screen.
func (s *Server) publishManagedHome(ctx context.Context, input homeEntry, rev frontend.HomeRevision) bool {
	c, f := s.homeCache(), input.flight
	pr := input.pr
	ctx = reqmemo.With(frontend.WithSectionHubScope(withRequest(ctx, &pr), input.scope))
	if s.plexMetaOn() {
		ctx = frontend.WithPlexSaferRating(ctx)
	}
	ctx = frontend.WithHomeModelWait(ctx)
	ctx = withHomeBuildRevision(withFullHomeRowBudget(ctx), &pr, rev)
	ctx, expiry, cacheable := s.getHost().TrackBrowseExpiry(withSectionHubGateRevision(ctx, rev))
	ctx = context.WithValue(ctx, homeProgressKey{}, func(b homeBuild) {
		snapshot := input
		snapshot.until, snapshot.checks = expiry.Until(), expiry.Checks()
		s.saveManagedProgress(input.tmpl.WithContext(ctx), snapshot, b)
	})
	r := input.tmpl.WithContext(ctx)
	b := s.buildHomeScreen(r, input.build)
	input.until, input.checks = expiry.Until(), expiry.Checks()
	if b.err != nil {
		c.mu.Lock()
		f.err = b.err
		c.mu.Unlock()
		return false
	}
	// A complete read can yield an empty page because of visibility, layout
	// or paging. A failed or incomplete read must never turn into that page.
	cutShort := b.isCutShort(ctx)
	if b.skipCache && !cutShort || b.outcome == homeFailed || pr.versionErr != nil || !cacheable || ctx.Err() != nil {
		s.saveManagedProgress(r, input, b)
		return false
	}
	if len(b.mc.Hub) == 0 {
		b.outcome = homeEmpty
	}
	if isSectionHome(input.route) && b.outcome == homeProvisional && !cutShort {
		s.saveManagedProgress(r, input, b)
		return false
	}
	entry, err := s.prepareHomeEntry(r, b, input)
	if err != nil {
		s.log.Error("encode response", "path", r.URL.Path, "err", err)
		return false
	}
	s.collectHomeEntryFacts(r, b, entry)
	s.storeHome(ctx, entry)
	c.mu.Lock()
	stored := c.entries[input.key] == entry
	if stored && ctx.Err() == nil {
		f.result = entry
		if entry.cutShort {
			notifyHomeFlight(f)
		}
	}
	c.mu.Unlock()
	if !stored {
		s.saveManagedProgress(r, input, b)
	}
	return stored && entry.cutShort
}
