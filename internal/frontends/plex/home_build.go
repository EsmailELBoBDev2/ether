package plex

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/frontend/kit/reqmemo"
	"github.com/braedonsaunders/ether/internal/frontend/kit/responseexpiry"
	"github.com/braedonsaunders/ether/internal/frontends/plex/model"
	"github.com/braedonsaunders/ether/internal/perftrace"
)

const (
	// homeBuildSlots is how many Home screens are built for clients at once, as
	// for the other protocols. It is less than PostgreSQL's catalogue pool, so
	// lists always find a place beside a slow build.
	homeBuildSlots = 3
	// homeViewerBuilds is how many of them one viewer's apps may take.
	homeViewerBuilds = 2
	// homeBehindBuilds is how many builds may go on that nobody waits for. They
	// use a place that people leave free, and give it back between two rows.
	homeBehindBuilds = 1
	// homeCutAfter is when a build that is not done answers with the rows it
	// has, or earlier, once half the time its client has left is over. Then it
	// builds the whole screen. Time spent waiting for a place does not count.
	homeCutAfter = 8 * time.Second
	// homeBuildCeiling ends a build that can no longer be of use. The time it
	// lets others go first does not count, up to homeMaxStale.
	homeBuildCeiling = 5 * time.Minute
	// homePatience is how long a request waits for a new screen while there is
	// a finished one to show. A normal server is done long before, and an app
	// that waits longer looks broken.
	homePatience = 2500 * time.Millisecond
	// homeOwnPatience is the same after a change the viewer or the owner made,
	// such as an episode watched: the old screen is only better than an error.
	homeOwnPatience = 10 * time.Second
	// homeUnfinishedPatience is the same when nothing changed, and only more of
	// what the finished screen lacked may be ready.
	homeUnfinishedPatience = time.Second
	// homeOldest is the oldest screen that may be shown while a new one is built.
	homeOldest = 6 * time.Hour
)

// homeShape is one kind of Home request: its cache key and how to build it.
type homeShape struct {
	key, route string
	build      homeBuildFunc
	last       *homeEntry // the stored screen, whose inputs have changed since
}

// strictHomeInputs say what a viewer may or wants to see. A screen from before a
// change to one of them is never shown again. "sections" is not one of them: it
// counts every change to a title of the whole catalogue. For viewers whom such a
// change can concern it counts as "titles" (homeStamps).
var strictHomeInputs = []string{"policy", "restricted", "viewer rules", "grants", "accounts", "account", "delegated", "libraries",
	"safety", "hidden", "not interested", "settings", "rights", "titles"}

// ownHomeInputs are the other changes that somebody made and looks for.
var ownHomeInputs = []string{"watched", "pending watch", "watchlist", "favorites", "playlists", "layout", "playing", "episode order", "play versions", "collection"}

// sharedHomeInputs change by themselves, whenever Ether has worked something out
// for anybody. Nobody looks for that, so nobody waits for it: the finished screen
// is shown, and the next one has it. "withdrawn" is not one of them: a title that
// cannot be played any more does not stay on a page.
var sharedHomeInputs = []string{"recommendations", "ranking", "sections", "library contents"}

func changedAny(changed, names []string) bool {
	return slices.ContainsFunc(changed, func(name string) bool { return slices.Contains(names, name) })
}

// availabilityChecks are the checks of a stored screen that only ask whether
// titles can be played, or whether more rows are ready. Any other may be about
// what the viewer may see.
var availabilityChecks = []string{"(*Catalog).browseEvidenceRevision.", "(*Catalog).conservativeEvidenceRevision.", "(*Catalog).trackBrowseGate", "(*Expiry).responseChecks."}

// onlyChecks reports that no other check than those of names failed.
func onlyChecks(failed []string, names ...string) bool {
	return !slices.ContainsFunc(failed, func(check string) bool {
		return !slices.ContainsFunc(names, func(name string) bool { return strings.Contains(check, name) })
	})
}

// finishedBut reports a whole screen that lacks nothing but changes to the
// sharedHomeInputs.
func (e *homeEntry) finishedBut(now homeStamp) bool {
	return !e.partial && e.outcome == homeComplete && e.hard.rights == now.rights && e.hard.titles == now.titles &&
		!slices.ContainsFunc(changedHomeInputs(e.hard, now, e.pluginItems), func(name string) bool { return !slices.Contains(sharedHomeInputs, name) })
}

// patience reports how long a request waits for a new screen before it gets
// this stored one. ok is false when it may not get it at all.
func (e *homeEntry) patience(ctx context.Context, now homeStamp) (wait time.Duration, ok bool) {
	if e.hard.rights != now.rights || e.hard.titles != now.titles || e.outcome != homeComplete || time.Since(e.builtAt) > homeOldest {
		return 0, false
	}
	changed := changedHomeInputs(e.hard, now, e.pluginItems)
	failed := e.checks.Failed(ctx)
	only := func(names ...string) bool { return onlyChecks(failed, names...) }
	switch {
	case changedAny(changed, strictHomeInputs), !only(availabilityChecks...):
		return 0, false
	case changedAny(changed, ownHomeInputs):
		return homeOwnPatience, true
	case len(changed) == 0 && len(failed) != 0 && only("(*Expiry).responseChecks."):
		return homeUnfinishedPatience, true
	}
	return homePatience, true
}

// sameInputs reports a screen built from the inputs of now, but for the
// recommendations and plugin sync: one that is on its way is the newest there is.
func (s homeStamp) sameInputs(now homeStamp) bool {
	return s.authorization == now.authorization && s.sectionCatalogue == now.sectionCatalogue
}

// homeWork builds one screen for the clients that wait for it. It belongs to
// the server: a request that runs out of time leaves it running, and the next
// one of the same shape waits for the same build instead of beginning again.
type homeWork struct {
	hard    homeStamp
	cancel  context.CancelFunc
	viewer  int64
	waiting int       // guarded by homeCache.mu
	until   time.Time // likewise: when the last of its clients gives up

	// part is the first rows of a screen that takes long. It is written before
	// parted closes, and never stored.
	part   *homeResult
	parted chan struct{}

	homeResult // written before done closes
	took       time.Duration
	done       chan struct{}
}

type homeResult struct {
	e          *homeEntry
	b          homeBuild
	err        error // the screen could not be built or encoded
	versionErr error
	revoked    bool // the viewer's rights changed while it was built
	revokedBy  []string
	// once: a title changed somewhere while it was built for a viewer with
	// limits. Those who already waited get it, and nobody after them.
	once bool
	// submitRatings runs once, after the first response.
	submitRatings func()
}

// serveHomeBuild answers a request whose screen is not stored.
func (s *Server) serveHomeBuild(w http.ResponseWriter, r *http.Request, shape homeShape, rev frontend.HomeRevision, hard homeStamp, soft string) {
	ctx := r.Context()
	pr := FromContext(ctx)
	// The build takes an admission of its own.
	frontend.ReleaseCatalogueViewer(ctx)
	var patience <-chan time.Time
	last := shape.last
	if last != nil {
		if wait, ok := last.patience(ctx, hard); ok {
			timer := time.NewTimer(wait)
			defer timer.Stop()
			patience = timer.C
		}
	}
	restamp := func() (err error) {
		fresh := reqmemo.Detach(ctx)
		if rev, _, err = s.homeRevision(fresh, pr.User); err == nil {
			hard, soft = s.homeResponseStamps(fresh, pr, rev, shape.route)
		}
		return err
	}
	serveLast := func() {
		if last.partial {
			writeHomePartialHeaders(w)
		}
		s.writeHomeEntry(w, r, last)
	}
	var work, outdated *homeWork // the first rows of outdated are not for this request
	for {
		work = s.homeWork(r, shape, rev, hard, soft)
		if work == nil {
			writeHTTPError(w, http.StatusServiceUnavailable) // closing
			return
		}
		var part *homeResult
		var waited bool // since before the first rows were ready
		var soon <-chan time.Time
		parted := work.parted
		select {
		case <-parted:
			// The whole screen is on its way.
			timer := time.NewTimer(homePatience)
			defer timer.Stop()
			parted, soon = nil, timer.C
		default:
		}
		if work == outdated {
			parted, soon = nil, nil
		}
		select {
		case <-work.done:
			s.leaveHomeWork(work)
			failed := errors.Join(work.err, work.b.err)
			if failed != nil && work != outdated && (homeRowUnread(work.b.err) || errors.Is(work.b.err, context.Canceled)) {
				part = work.part // better than an error, unless it is about rights
			}
		case <-parted:
			s.leaveHomeWork(work)
			part, waited = work.part, true
		case <-soon:
			s.leaveHomeWork(work)
			part = work.part
		case <-patience:
			patience = nil
			s.leaveHomeWork(work)
			// Rights may have changed while the request waited.
			if err := restamp(); err != nil {
				s.writeErr(w, r, err)
				return
			}
			if _, ok := last.patience(ctx, hard); !ok {
				continue
			}
			serveLast()
			return
		case <-ctx.Done():
			s.leaveHomeWork(work)
			return
		}
		if part != nil {
			if err := restamp(); err != nil {
				s.writeErr(w, r, err)
				return
			}
			// A whole screen from before is better than a part of the new one.
			if last != nil {
				if _, ok := last.patience(ctx, hard); ok {
					serveLast()
					return
				}
			}
			// Who comes later is told apart as for a stored screen.
			if of := part.e; of.hard.rights == hard.rights && (waited || of.hard.titles == hard.titles &&
				responseexpiry.Valid(of.until, s.now()) && onlyChecks(of.checks.Failed(ctx), availabilityChecks...)) {
				writeHomePartialHeaders(w)
				s.writeHomeEntry(w, r, part.e)
				return
			}
			outdated = work
			continue
		}
		if !work.revoked {
			if work.hard.sameInputs(hard) || work.took >= homePatience {
				break
			}
			continue // it began before a change this request must see
		}
		// What this viewer may see changed meanwhile. Nobody gets that screen.
		if err := restamp(); err != nil {
			s.writeErr(w, r, err)
			return
		}
	}
	e, b := work.e, work.b
	pr.versionErr = work.versionErr
	if b.err != nil {
		writePluginShelfError(w, b.err)
		return
	}
	if errors.Is(work.err, context.Canceled) || errors.Is(work.err, context.DeadlineExceeded) {
		w.Header().Set("Retry-After", "1")
		writeHTTPError(w, http.StatusServiceUnavailable)
		return
	}
	if work.err != nil {
		s.log.Error("build Home", "path", r.URL.Path, "err", work.err)
		writeHTTPError(w, http.StatusInternalServerError)
		return
	}
	publishHomePartial(r, e.body)
	if b.skipCache || b.partial || b.outcome == homeFailed || work.once {
		writeHomePartialHeaders(w)
	}
	if s.writeHomeEntry(w, r, e) {
		work.submitRatings()
	}
}

func (s *Server) writeHomeEntry(w http.ResponseWriter, r *http.Request, e *homeEntry) bool {
	pr := FromContext(r.Context())
	written := s.writeBody(w, r, http.StatusOK, e.body, e.gz, e.offset, e.total)
	s.recordCompactImpressions(pr, s.hubContext(pr, e.section), e.impressions)
	s.warmKey(r.Context(), pr, e.warm)
	return written
}

// homeWork returns the running build of this shape, or starts one. It returns
// nil when the server is closing.
func (s *Server) homeWork(r *http.Request, shape homeShape, rev frontend.HomeRevision, hard homeStamp, soft string) *homeWork {
	c := s.homeCache()
	until, _ := r.Context().Deadline()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closing {
		return nil
	}
	if work := c.builds[shape.key]; work != nil {
		// A newer model or plugin sync does not count here: the screen on its
		// way is the newest there is, and the next request sees the change.
		// Neither does another change that leaves the viewer's rights alone: on
		// a slow disk one comes during every build, and none would ever finish.
		if !changedAny(changedHomeInputs(work.hard, hard, false), strictHomeInputs) {
			work.waiting++
			if until.After(work.until) {
				work.until = until
			}
			return work
		}
		if work.waiting == 0 {
			work.cancel() // nobody may be given it any more
		}
	}
	// Everything the request carried stays, but its end: the build has its own.
	pr := *FromContext(r.Context())
	if end, ok := r.Context().Deadline(); ok {
		// Only slow plugin shelves are left out in time for this request.
		if at, _ := r.Context().Value(pluginHomeDeadlineKey{}).(time.Time); end.Add(-pluginShelfHomeWriteMargin).Before(at) {
			r = r.WithContext(context.WithValue(r.Context(), pluginHomeDeadlineKey{}, end.Add(-pluginShelfHomeWriteMargin)))
		}
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), homeMaxStale)
	ctx = perftrace.WithRequest(reqmemo.With(withRequest(ctx, &pr)), nil)
	work := &homeWork{hard: hard, cancel: cancel, viewer: pr.User.ID, waiting: 1, until: until, parted: make(chan struct{}), done: make(chan struct{}),
		homeResult: homeResult{submitRatings: func() {}}}
	c.builds[shape.key] = work
	c.generation++
	tmpl, prc := detachedTemplate(r, &pr)
	entry := homeEntry{key: shape.key, route: shape.route, hard: hard, soft: soft, generation: c.generation, smallHost: frontend.SmallHostHomeRead(ctx),
		scope: frontend.SectionHubScopeFrom(ctx), build: shape.build, tmpl: tmpl, pr: prc}
	c.activity.Add()
	s.wg.Add(1)
	measured := perftrace.BeginBackgroundWork(ctx)
	go func() {
		defer s.wg.Done()
		defer measured()
		defer c.activity.Done()
		defer cancel()
		defer context.AfterFunc(s.ctx, cancel)()
		if begin := s.getHost().BeginPageBuild; begin != nil {
			defer begin()()
		}
		s.runHomeWork(ctx, work, entry, rev)
	}()
	return work
}

func (s *Server) leaveHomeWork(work *homeWork) {
	c := s.homeCache()
	c.mu.Lock()
	work.waiting--
	c.mu.Unlock()
}

// enter waits for a place to build in. People come first, in the order they came:
// a build that nobody waits for never keeps one of them waiting, and the apps of
// one viewer leave room for everybody else.
func (c *homeCache) enter(ctx context.Context, work *homeWork) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.line = append(c.line, work)
	defer func() { c.line = slices.DeleteFunc(c.line, func(w *homeWork) bool { return w == work }) }()
	poll := time.NewTicker(20 * time.Millisecond)
	defer poll.Stop()
	for !c.nextLocked(work) {
		c.mu.Unlock()
		select {
		case <-poll.C:
		case <-ctx.Done():
		}
		c.mu.Lock()
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	c.building[work] = true
	return nil
}

// nextLocked reports whether it is work's turn: there is a place for it, and
// none who came earlier could take it.
func (c *homeCache) nextLocked(work *homeWork) bool {
	if !c.fitsLocked(work) {
		return false
	}
	for _, earlier := range c.line {
		if earlier == work {
			break
		}
		if earlier.waiting > 0 && c.fitsLocked(earlier) {
			return false
		}
	}
	return true
}

func (c *homeCache) fitsLocked(work *homeWork) bool {
	var people, own, behind int
	for w := range c.building {
		switch {
		case w.waiting == 0:
			behind++
		case w.viewer == work.viewer:
			own++
			people++
		default:
			people++
		}
	}
	if work.waiting > 0 {
		return people < homeBuildSlots && own < homeViewerBuilds
	}
	return people+behind < homeBuildSlots && behind < homeBehindBuilds &&
		!slices.ContainsFunc(c.line, func(w *homeWork) bool { return w.waiting > 0 })
}

// cutAt is when a build that begins now answers with the rows it has.
func (c *homeCache) cutAt(work *homeWork, now time.Time) time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	if left := work.until.Sub(now); left > 0 && left/2 < homeCutAfter {
		return now.Add(left / 2)
	}
	return now.Add(homeCutAfter)
}

func (c *homeCache) leave(work *homeWork) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.building, work)
}

// homeClock ends a build after homeBuildCeiling of work.
type homeClock struct {
	left  time.Duration
	since time.Time
	timer *time.Timer
	end   context.CancelFunc
}

func newHomeClock(end context.CancelFunc) *homeClock {
	k := &homeClock{left: homeBuildCeiling, end: end}
	k.run()
	return k
}

func (k *homeClock) run() {
	k.since, k.timer = time.Now(), time.AfterFunc(k.left, k.end)
}

func (k *homeClock) stop() {
	k.timer.Stop()
	k.left = max(0, k.left-time.Since(k.since))
}

type homeStepsKey struct{}

// homeSteps lets the build of a screen stop between two rows.
type homeSteps struct {
	c            *homeCache
	work         *homeWork
	clock        *homeClock
	started, end time.Time // no end: the whole screen
	cut          atomic.Bool
}

// homeStep is called before each part of a screen that can be left out. A build
// that nobody waits for lets people go first here. It returns false once the
// screen has to be shown as it is.
func homeStep(ctx context.Context) bool {
	steps, ok := ctx.Value(homeStepsKey{}).(*homeSteps)
	if !ok {
		return true
	}
	steps.c.mu.Lock()
	unwanted := steps.work.waiting == 0
	steps.c.mu.Unlock()
	if unwanted {
		// The place and the viewer's admission both go back.
		steps.clock.stop()
		_ = frontend.DuringPublicationWait(ctx, func() error {
			steps.c.leave(steps.work)
			return steps.c.enter(ctx, steps.work)
		})
		steps.clock.run()
	}
	if ctx.Err() != nil || !steps.end.IsZero() && !time.Now().Before(steps.end) {
		steps.cut.Store(true)
		return false
	}
	return true
}

// homeIsSlow reports a build that has used a good part of its time.
func homeIsSlow(ctx context.Context) bool {
	steps, ok := ctx.Value(homeStepsKey{}).(*homeSteps)
	return ok && !steps.end.IsZero() && time.Since(steps.started) > steps.end.Sub(steps.started)/4
}

func (s *Server) runHomeWork(ctx context.Context, work *homeWork, entry homeEntry, rev frontend.HomeRevision) {
	c := s.homeCache()
	started := time.Now()
	defer func() {
		// A request's panic would end only that request.
		if v := recover(); v != nil {
			work.err = fmt.Errorf("panic: %v", v)
			s.log.Error("Plex Home build panicked", "route", entry.route, "panic", v, "stack", string(debug.Stack()))
		}
		work.took = time.Since(started)
		c.mu.Lock()
		if c.builds[entry.key] == work {
			delete(c.builds, entry.key)
		}
		waiting := work.waiting
		c.mu.Unlock()
		close(work.done)
		if waiting == 0 {
			work.submitRatings()
		}
		s.log.Debug("Plex Home built", "route", entry.route, "took", work.took.Round(time.Millisecond), "waiting", waiting, "revoked", work.revoked, "changed", strings.Join(work.revokedBy, ", "), "err", errors.Join(work.err, work.b.err))
	}()
	pr := FromContext(ctx)
	if err := c.enter(ctx, work); err != nil {
		work.err = err
		return
	}
	defer c.leave(work)
	ctx, release, err := frontend.AdmitCatalogueViewer(ctx, pr.User.ID)
	if err != nil {
		work.err = err
		return
	}
	defer release()
	clock := newHomeClock(work.cancel)
	defer clock.stop()
	begun := time.Now()
	first := &homeSteps{c: c, work: work, clock: clock, started: begun, end: c.cutAt(work, begun)}
	result := s.homePass(context.WithValue(ctx, homeStepsKey{}, first), entry, rev)
	if !first.cut.Load() || result.revoked || errors.Join(result.err, result.b.err) != nil {
		work.homeResult = result
		return
	}
	if len(result.b.mc.Hub) > 0 {
		work.part = &result
		close(work.parted)
	}
	s.log.Info("Plex Home takes long, the first rows were shown", "route", entry.route, "rows", len(result.b.mc.Hub), "took", time.Since(started).Round(time.Millisecond))
	// Nothing the first rows left out may stay remembered as missing.
	whole := *pr
	whole.versionErr = nil
	ctx = context.WithValue(reqmemo.With(withRequest(ctx, &whole)), homeRefreshKey{}, true)
	ctx = context.WithValue(ctx, homeStepsKey{}, &homeSteps{c: c, work: work, clock: clock})
	homeStep(ctx) // those who got the first rows may be gone
	work.homeResult = s.homePass(ctx, entry, rev)
}

// homePass builds the screen once, and stores it if it is whole.
func (s *Server) homePass(ctx context.Context, entry homeEntry, rev frontend.HomeRevision) (work homeResult) {
	work.submitRatings = func() {}
	pr := FromContext(ctx)
	buildCtx, expiry, cacheable := s.getHost().TrackBrowseExpiry(withSectionHubGateRevision(ctx, rev))
	r := entry.tmpl.WithContext(buildCtx)
	b := s.buildHomeScreen(r, entry.build)
	steps, _ := ctx.Value(homeStepsKey{}).(*homeSteps)
	cut := steps != nil && steps.cut.Load()
	b.partial = b.partial || cut
	work.b, work.versionErr = b, pr.versionErr
	if b.err != nil {
		return
	}
	if err := ctx.Err(); err != nil {
		work.err = err
		return
	}
	// Building again after a change to a title somewhere would never end while
	// titles are written, so a viewer with limits gets this one, without the
	// titles they may not see any more.
	if entry.hard.titles != "" {
		now, _, err := s.homeRevision(reqmemo.Detach(ctx), pr.User)
		if err == nil {
			if hard, _ := s.homeStamps(ctx, pr, now, entry.route); hard.titles != entry.hard.titles {
				work.once = true
				err = s.dropForbiddenTitles(reqmemo.Detach(ctx), pr, b.mc)
			}
		}
		if err != nil {
			work.err = err
			return
		}
	}
	entry.pluginItems, entry.until, entry.checks = b.pluginItems, expiry.Until(), expiry.Checks()
	e, err := s.prepareHomeEntry(r, b, entry)
	if err != nil {
		work.err = err
		return
	}
	s.collectHomeEntryFacts(r, b, e)
	work.e = e
	// A stored screen is compared with the viewer's stamp whenever it is served.
	// The clients that wait for this one compared theirs before it was built.
	now, _, err := s.homeRevision(reqmemo.Detach(ctx), pr.User)
	if err == nil {
		hard, _ := s.homeStamps(ctx, pr, now, entry.route)
		if work.revoked = hard.rights != entry.hard.rights; work.revoked {
			work.revokedBy = changedHomeInputs(entry.hard, hard, false)
		}
		work.once = work.once || hard.titles != entry.hard.titles
	}
	if err != nil || work.revoked {
		work.revoked = true
		return
	}
	if work.once || cut {
		return
	}
	// Publish before the response can reach another device and before browse
	// prewarming or impression recording schedules follow-up work.
	submit := pr.versionErr == nil
	if !b.skipCache && cacheable && submit {
		submit = s.storeHome(buildCtx, e)
		if submit && b.deferredShelf {
			s.queueHomeRefresh(e.key, e)
		}
	}
	if submit {
		work.submitRatings = sync.OnceFunc(b.submitPosterRatings)
	}
	return work
}

// dropForbiddenTitles takes the titles out of a finished screen that the viewer
// may not see now. It reads them again, with the limits that hold now.
func (s *Server) dropForbiddenTitles(ctx context.Context, pr *Request, mc *model.MediaContainer) error {
	ctx = withStoredPolicy(s.exp().NoProviderWait(ctx)) // as while it was built
	var stored, plugin []frontend.RatingKey
	checked := map[frontend.RatingKey]bool{}
	allowed := map[frontend.RatingKey]bool{}
	for _, hub := range mc.Hub {
		for _, item := range hub.Metadata {
			key, err := frontend.ParseRatingKey(item.RatingKey)
			if err != nil || checked[key] {
				continue // a playlist, a channel
			}
			switch kind := key.Kind(); {
			case s.isExpKindKey(key):
				plugin = append(plugin, key)
			case kind == frontend.KindMovie, kind == frontend.KindShow, kind == frontend.KindSeason, kind == frontend.KindEpisode:
				stored = append(stored, key)
			default:
				continue
			}
			checked[key] = true
		}
	}
	if len(stored) > 0 {
		reader, ok := s.catalog().(frontend.CachedTitleBatchReader)
		if !ok {
			return frontend.ErrNotAvailable
		}
		rows, err := reader.CachedGetMany(ctx, stored)
		if err != nil {
			return err
		}
		// That read leaves out what has a file of its own but no release yet.
		// The check below still asks whether this viewer may see it.
		if owned, ok := s.catalog().(frontend.SessionTitleCatalog); ok && len(rows) < len(stored) {
			more, err := owned.SessionTitles(ctx, slices.DeleteFunc(slices.Clone(stored), func(key frontend.RatingKey) bool {
				_, found := rows[key]
				return found
			}))
			if err != nil {
				return err
			}
			all := make(map[frontend.RatingKey]frontend.Title, len(stored))
			maps.Copy(all, rows)
			maps.Copy(all, more)
			rows = all
		}
		keys := slices.Collect(maps.Keys(rows))
		titles := make([]frontend.Title, len(keys))
		for i, key := range keys {
			titles[i] = rows[key] // a merged title answers under the key asked for
		}
		ctx := s.withSeriesRows(s.withRatingBatch(ctx, pr.User, titles), pr.User, titles)
		ctx = s.visibilityCtx(ctx).PrepareTitles(ctx, pr.User, titles)
		for i, key := range keys {
			allowed[key] = s.playableTitle(ctx, pr.User, &titles[i])
		}
	}
	if len(plugin) > 0 {
		reader, ok := s.exp().(frontend.TitleBatchReader)
		if !ok {
			return frontend.ErrNotAvailable
		}
		titles, err := reader.BatchTitles(ctx, pr.User, plugin)
		if err != nil {
			return err
		}
		for i := range titles {
			allowed[titles[i].Key] = s.canSeePluginTitle(ctx, pr.User, &titles[i])
		}
	}
	hubs := mc.Hub[:0]
	for _, hub := range mc.Hub {
		kept := slices.DeleteFunc(slices.Clone(hub.Metadata), func(item model.Metadata) bool {
			key, err := frontend.ParseRatingKey(item.RatingKey)
			return err == nil && checked[key] && !allowed[key]
		})
		if gone := len(hub.Metadata) - len(kept); gone > 0 {
			if len(kept) == 0 {
				continue
			}
			hub.Metadata, hub.Size = kept, len(kept)
			if hub.TotalSize != nil {
				hub.TotalSize = model.Ptr(max(*hub.TotalSize-gone, len(kept)))
			}
		}
		hubs = append(hubs, hub)
	}
	if mc.Size == len(mc.Hub) {
		mc.Size = len(hubs)
	}
	mc.Hub = hubs
	return ctx.Err()
}
