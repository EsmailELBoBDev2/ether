package personalize

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

// holdGenerator makes a generator wait until release is closed.
func holdGenerator(t *testing.T, kind string) (release chan struct{}) {
	t.Helper()
	release = make(chan struct{})
	i := slices.IndexFunc(generators, func(g generator) bool { return g.kind == kind })
	run := generators[i].run
	generators[i].run = func(b *builder) []*candRow {
		<-release
		return run(b)
	}
	t.Cleanup(func() { generators[i].run = run })
	return release
}

// After an update from a release that stored no recommendations there is no
// model at all. The first Home waits for the quick rows and says that more
// come; once the model is whole, Home has all of them.
func TestFirstHomeWithoutAnyModel(t *testing.T) {
	release := holdGenerator(t, KindShowcase)
	h := newHarness(t, func(o *Options) { o.FirstModelWait = time.Minute })
	u := core.User{ID: 9, Username: "new"}
	home := func() (ids []string, pending bool) {
		ctx := core.WithHomeWorkPending(context.Background(), func() { pending = true })
		hubs, err := h.e.HomeHubsFor(ctx, &u, hubContext(testNow, core.DeviceTV), 12)
		if err != nil {
			t.Fatal(err)
		}
		for _, hub := range hubs {
			ids = append(ids, hub.ID)
		}
		return ids, pending
	}
	showcase := func(id string) bool { return strings.HasPrefix(id, "home.showcase.") }

	first, pending := home()
	if !slices.Contains(first, "home.top10.today") || slices.ContainsFunc(first, showcase) || !pending {
		t.Fatalf("first Home: %v, pending %v; want the quick rows, marked unfinished", first, pending)
	}
	shared := h.e.ensureModel(genericID)
	close(release)
	<-shared.done
	if shared.err != nil {
		t.Fatal(shared.err)
	}
	whole, pending := home()
	if !slices.ContainsFunc(whole, showcase) || pending {
		t.Fatalf("Home with the whole model: %v, pending %v", whole, pending)
	}
	var stored int
	if err := h.db.QueryRow(`SELECT COUNT(*) FROM home_published WHERE kind=? AND scope=?`, modelOutputKind, modelOutputScope(genericID)).Scan(&stored); err != nil || stored != 1 {
		t.Fatalf("%d shared models stored: %v", stored, err)
	}
}

// Jellyfin and Emby apps keep the list of rows they are given, so theirs waits
// for the whole model, also when other apps already have the quick rows.
func TestWholeHomeWaitsForTheWholeFirstModel(t *testing.T) {
	release := holdGenerator(t, KindShowcase)
	h := newHarness(t, func(o *Options) { o.FirstModelWait = time.Minute })
	u := core.User{ID: 9, Username: "new"}
	home := func(ctx context.Context) (showcase, pending bool) {
		ctx = core.WithHomeWorkPending(ctx, func() { pending = true })
		hubs, err := h.e.HomeHubsFor(ctx, &u, hubContext(testNow, core.DeviceTV), 12)
		if err != nil {
			t.Error(err)
		}
		return slices.ContainsFunc(hubs, func(hub core.Hub) bool { return strings.HasPrefix(hub.ID, "home.showcase.") }), pending
	}
	if showcase, pending := home(context.Background()); showcase || !pending {
		t.Fatalf("quick rows: showcase %v, pending %v", showcase, pending)
	}
	shared := h.e.ensureModel(genericID)
	answered := make(chan struct{})
	go func() {
		defer close(answered)
		if showcase, pending := home(core.WithWholeHome(context.Background())); !showcase || pending {
			t.Errorf("whole Home: showcase %v, pending %v", showcase, pending)
		}
		select {
		case <-shared.done:
		default:
			t.Error("a whole Home was answered before the model was whole")
		}
	}()
	close(release)
	<-answered
}

// A build that takes longer than Home may wait does not hold Home up.
func TestFirstHomeGivesUpOnASlowModel(t *testing.T) {
	release := holdGenerator(t, KindTop10Today)
	h := newHarness(t, func(o *Options) { o.FirstModelWait = time.Millisecond })
	defer close(release)
	pending := false
	ctx := core.WithHomeWorkPending(context.Background(), func() { pending = true })
	if _, err := h.e.HomeHubsFor(ctx, &core.User{ID: 9}, hubContext(testNow, core.DeviceTV), 12); err != nil || !pending {
		t.Fatalf("Home without a model: pending %v, %v", pending, err)
	}
}

// The start builds the shared model when none was ever stored, and only then.
func TestStartBuildsAMissingSharedModel(t *testing.T) {
	h := newHarness(t, nil)
	asked := func(e *Engine) (*flight, bool) {
		e.ReadAhead(9)
		e.mu.Lock()
		ahead := e.ahead[genericID]
		e.mu.Unlock()
		<-ahead.done
		e.mu.Lock()
		defer e.mu.Unlock()
		return e.flights[genericID], e.flights[genericID] != nil || e.models[genericID] != nil
	}
	building, ok := asked(h.e)
	if !ok {
		t.Fatal("nobody builds the first shared model")
	}
	if building != nil {
		<-building.done
	}
	opts := h.e.opts
	again, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	if _, ok := asked(again); ok {
		t.Fatal("a stored shared model was built again at the start")
	}
}

// The whole model can come in the same clock minute as the first one. A viewer
// whose model was chosen for that minute sees it at once all the same.
func TestWholeModelInTheMinuteOfTheFirst(t *testing.T) {
	for _, correction := range []bool{false, true} {
		h := newHarness(t, func(o *Options) { o.FirstModelWait = time.Minute })
		u := core.User{ID: 9, Username: "new"}
		// The viewer's own build is not held, only the shared one.
		release := make(chan struct{})
		i := slices.IndexFunc(generators, func(g generator) bool { return g.kind == KindShowcase })
		run := generators[i].run
		generators[i].run = func(b *builder) []*candRow {
			if b.generic {
				<-release
			}
			return run(b)
		}
		home := func() (showcase, pending bool) {
			ctx := core.WithHomeWorkPending(context.Background(), func() { pending = true })
			hubs, err := h.e.HomeHubsFor(ctx, &u, hubContext(testNow, core.DeviceTV), 12)
			if err != nil {
				t.Fatal(err)
			}
			return slices.ContainsFunc(hubs, func(hub core.Hub) bool { return strings.HasPrefix(hub.ID, "home.showcase.") }), pending
		}
		home()
		<-h.e.ensureModel(u.ID).done
		if correction {
			// A correction is being built: the page uses the shared model.
			h.e.mu.Lock()
			h.e.flights[u.ID] = &flight{done: make(chan struct{}), fresh: true, started: true}
			h.e.mu.Unlock()
		}
		if _, pending := home(); !pending {
			t.Fatalf("correction %v: Home on a first model is not marked unfinished", correction)
		}
		shared := h.e.ensureModel(genericID)
		close(release)
		<-shared.done
		showcase, pending := home()
		if pending || correction && !showcase || strings.HasSuffix(h.e.PageListingRevision(u.ID, testNow), ".first") {
			t.Errorf("correction %v, whole model in the same minute: showcase %v, pending %v, revision %s", correction, showcase, pending, h.e.PageListingRevision(u.ID, testNow))
		}
		h.e.mu.Lock()
		if correction {
			delete(h.e.flights, u.ID)
		}
		h.e.mu.Unlock()
		generators[i].run = run
	}
}
