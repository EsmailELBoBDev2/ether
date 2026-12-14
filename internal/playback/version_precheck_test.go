package playback

import (
	"context"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

type precheckCall struct {
	key      core.RatingKey
	selector string
	offer    string
	limit    int
}

// precheckResolver is the harness resolver plus resolver.PrecheckVersions.
type precheckResolver struct {
	*fakeResolver
	calls chan precheckCall
}

func (r *precheckResolver) PrecheckVersions(_ context.Context, req core.ResolveRequest, selector string, offer core.Release, limit int) int {
	r.calls <- precheckCall{key: req.Title.Key, selector: selector, offer: offer.ID, limit: limit}
	return 1
}

func withPrecheckResolver(r **precheckResolver) harnessOpt {
	return func(h *harness, _ *Options) {
		*r = &precheckResolver{fakeResolver: h.resolver, calls: make(chan precheckCall, 8)}
		h.testResolver = *r
	}
}

func expectPrecheck(t *testing.T, r *precheckResolver) precheckCall {
	t.Helper()
	select {
	case c := <-r.calls:
		return c
	case <-time.After(5 * time.Second):
		t.Fatal("no version pre-check ran")
	}
	return precheckCall{}
}

func expectNoPrecheck(t *testing.T, r *precheckResolver) {
	t.Helper()
	select {
	case c := <-r.calls:
		t.Fatalf("unexpected version pre-check %+v", c)
	case <-time.After(100 * time.Millisecond):
	}
}

// An opened detail page pre-checks its filled version slots beside Auto's
// warm-up, at most detailVersionPrechecks of them and once per cooldown; a
// reopened page does not ask again.
func TestDetailWarmPrechecksVersionSlotsBounded(t *testing.T) {
	var pre *precheckResolver
	h := newHarness(t, []*fakeRelease{mkv("r1", 2<<30, 90*time.Minute)}, []string{"r1"}, withPrecheckResolver(&pre))
	caps := defaultCaps("slots-client")
	user := &core.User{ID: 41, Username: "slots"}
	if !h.m.Prewarm(context.Background(), user, movieKey, caps, core.PrewarmOptions{Reason: core.PrewarmDetail}) {
		t.Fatal("detail warm skipped")
	}
	c := expectPrecheck(t, pre)
	if c.key != movieKey || c.selector != "" || c.limit != detailVersionPrechecks {
		t.Fatalf("detail pre-check = %+v", c)
	}
	// The page is opened again: Auto's warm entry exists and the pre-check
	// is inside its cooldown.
	h.m.Prewarm(context.Background(), user, movieKey, caps, core.PrewarmOptions{Reason: core.PrewarmDetail})
	expectNoPrecheck(t, pre)
}

// Owners who turned detail warm-ups off get no pre-checks either.
func TestVersionPrecheckFollowsDetailWarmupSetting(t *testing.T) {
	var pre *precheckResolver
	off := func(h *harness, _ *Options) { h.cfg.Cache.DetailWarmup = "off" }
	h := newHarness(t, []*fakeRelease{mkv("r1", 2<<30, 90*time.Minute)}, []string{"r1"}, withPrecheckResolver(&pre), off)
	caps := defaultCaps("off-client")
	user := &core.User{ID: 42, Username: "off"}
	h.m.Prewarm(context.Background(), user, movieKey, caps, core.PrewarmOptions{Reason: core.PrewarmDetail})
	if h.m.PrecheckVersion(context.Background(), user, movieKey, caps, core.VersionSelectorPrefix+"eyJrIjoidGllciJ9", core.Release{}) {
		t.Fatal("pre-check scheduled with detail warm-ups off")
	}
	expectNoPrecheck(t, pre)
}

// A picked version's item read pre-checks that version only. It makes no
// warm entry (Auto's warm-up and Auto plays cannot take it), refuses Auto,
// series and plugin items, and a client reading items like a library sync.
func TestPickedVersionPrecheckMakesNoWarmEntryAndIsGated(t *testing.T) {
	var pre *precheckResolver
	h := newHarness(t, []*fakeRelease{mkv("r1", 2<<30, 90*time.Minute)}, []string{"r1"}, withPrecheckResolver(&pre))
	caps := defaultCaps("pick-client")
	user := &core.User{ID: 43, Username: "pick"}
	slot := core.VersionSelectorPrefix + "eyJrIjoidGllciJ9"
	ctx := context.Background()

	if h.m.PrecheckVersion(ctx, user, movieKey, caps, core.KindAutoVersionID, core.Release{}) || h.m.PrecheckVersion(ctx, user, movieKey, caps, "", core.Release{}) {
		t.Fatal("Auto was pre-checked as a picked version")
	}
	if h.m.PrecheckVersion(ctx, user, core.ShowKey(1396), caps, slot, core.Release{}) {
		t.Fatal("a series was pre-checked")
	}
	if !h.m.PrecheckVersion(ctx, user, movieKey, caps, slot, core.Release{ID: "r-slot"}) {
		t.Fatal("picked version not pre-checked")
	}
	c := expectPrecheck(t, pre)
	if c.key != movieKey || c.selector != slot || c.offer != "r-slot" || c.limit != 1 {
		t.Fatalf("picked pre-check = %+v", c)
	}
	h.m.mu.Lock()
	warm := len(h.m.warm)
	h.m.mu.Unlock()
	if warm != 0 {
		t.Fatalf("picked version pre-check made %d warm entries", warm)
	}
	if h.m.PrecheckVersion(ctx, user, movieKey, caps, slot, core.Release{ID: "r-slot"}) {
		t.Fatal("same pick pre-checked twice inside the cooldown")
	}

	crawler := defaultCaps("crawler-client")
	for i := range 10 {
		core.DetailBurst(user.ID, crawler.ClientID, core.MovieKey(int64(7000+i)))
	}
	if h.m.PrecheckVersion(ctx, user, movieKey, crawler, slot, core.Release{}) {
		t.Fatal("a library-sync client got a pre-check")
	}
	expectNoPrecheck(t, pre)
}

type playRaceResolver struct {
	core.Resolver
	warmStarted chan struct{}
	releaseWarm chan struct{}
	playStarted chan struct{}
	playStopped chan struct{}
}

func (r *playRaceResolver) Resolve(ctx context.Context, req core.ResolveRequest) (*core.Resolution, error) {
	if core.IndexerPurpose(ctx) == core.IndexerPurposeWarmup {
		r.warmStarted <- struct{}{}
		select {
		case <-r.releaseWarm:
			return r.Resolver.Resolve(ctx, req)
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	r.playStarted <- struct{}{}
	<-ctx.Done()
	close(r.playStopped)
	return nil, ctx.Err()
}

func TestJellyfinPlayJoinsRunningDetailWarm(t *testing.T) {
	h := newHarness(t, []*fakeRelease{mkv("r1", 2<<30, 90*time.Minute)}, []string{"r1"})
	resolver := &playRaceResolver{
		Resolver: h.resolver, warmStarted: make(chan struct{}, 1), releaseWarm: make(chan struct{}),
		playStarted: make(chan struct{}, 1), playStopped: make(chan struct{}),
	}
	h.m.deps.Resolver = resolver
	caps := defaultCaps("jf-join")
	caps.Protocol = "jellyfin"
	user := &core.User{ID: 44, Username: "jf"}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if !h.m.Prewarm(ctx, user, movieKey, caps, core.PrewarmOptions{Reason: core.PrewarmDetail}) {
		t.Fatal("detail warm skipped")
	}
	select {
	case <-resolver.warmStarted:
	case <-ctx.Done():
		t.Fatal("warm-up never started resolving")
	}
	go func() {
		select {
		case <-resolver.playStarted:
			close(resolver.releaseWarm)
		case <-ctx.Done():
		}
	}()
	ps, err := h.m.PrepareSurface(core.WithPlaybackDelivery(ctx), user, movieKey, caps, "", false)
	if err != nil || ps == nil || ps.Resolution == nil || ps.Resolution.Release.ID != "r1" {
		t.Fatalf("Play = %+v, %v", ps, err)
	}
	select {
	case <-resolver.playStopped:
	default:
		t.Fatal("warm-up won without canceling Play's competing resolve")
	}
	if resolves, probes := counts(h); resolves != 1 || probes != 1 || h.engine.openCount() != 1 {
		t.Fatalf("Jellyfin Play repeated warm work: resolves=%d probes=%d opens=%d", resolves, probes, h.engine.openCount())
	}
}
