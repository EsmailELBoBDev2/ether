package livetv

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

func TestAppAvailabilityOffersLiveTVUntilViewerCheckCompletes(t *testing.T) {
	s := testService(t, Options{})
	ctx := core.WithLiveApp(t.Context(), "vela")
	viewer := &core.User{ID: 7}
	if visible, _ := s.AppAvailability(ctx, viewer); visible {
		t.Fatal("empty server advertised Live TV")
	}
	saveAccessChannels(t, s, "a")
	if err := s.SavePolicy(ctx, Policy{UserID: viewer.ID, Restricted: true}); err != nil {
		t.Fatal(err)
	}

	// Hold the worker so the first request always observes a cold cache.
	unblock := make(chan struct{})
	release := sync.OnceFunc(func() { close(unblock) })
	defer release()
	s.appAvailability.enqueue(func() { <-unblock })
	if visible, archiveDays := s.AppAvailability(ctx, viewer); !visible || archiveDays != 0 {
		t.Fatalf("cold availability = %v, %d archive days", visible, archiveDays)
	}

	release()
	if err := s.WaitForAppAvailability(ctx, viewer); err != nil {
		t.Fatal(err)
	}
	if visible, _ := s.AppAvailability(ctx, viewer); visible {
		t.Fatal("Live TV remained advertised after confirming no visible channels")
	}
}

func TestAppAvailabilityShutdownReleasesQueuedChecks(t *testing.T) {
	// Queue two real reads before scheduling the worker so shutdown always
	// races outstanding work, independent of scheduler timing.
	s := &Service{o: Options{DB: store.OpenTest(t)}}
	s.hasChannels.Store(true)
	s.appAvailability.entries = make(map[appAudience]*appAvailabilityEntry)
	s.appAvailability.wake = make(chan struct{}, 1)
	s.appAvailabilityDone = make(chan struct{})
	s.appAvailabilityContext, s.appAvailabilityCancel = context.WithCancel(t.Context())
	defer s.appAvailabilityCancel()
	ctx := core.WithLiveApp(t.Context(), "vela")
	var checks []*appAvailabilityCheck
	for _, id := range []int64{7, 8} {
		viewer := &core.User{ID: id}
		_, check, err := s.readAppAvailability(ctx, viewer, availabilityAudience(ctx, viewer))
		if err != nil || check == nil {
			t.Fatalf("queue viewer %d: check=%v err=%v", id, check, err)
		}
		checks = append(checks, check)
	}
	idle := s.AppAvailabilityIdle()
	if idle == nil {
		t.Fatal("queued checks did not register activity")
	}
	s.appAvailabilityCancel()
	s.runAppAvailability()
	select {
	case <-idle:
	default:
		t.Fatal("shutdown left availability busy")
	}
	for _, check := range checks {
		select {
		case <-check.done:
			if !errors.Is(check.err, context.Canceled) {
				t.Fatalf("queued check returned %v", check.err)
			}
		default:
			t.Fatal("shutdown stranded a viewer check")
		}
	}
	viewer := &core.User{ID: 9}
	_, check, err := s.readAppAvailability(ctx, viewer, availabilityAudience(ctx, viewer))
	if !errors.Is(err, context.Canceled) || check != nil || s.AppAvailabilityIdle() != nil {
		t.Fatalf("read after shutdown: check=%v err=%v", check, err)
	}
}

func TestHomeOnNowUsesPreparedSelection(t *testing.T) {
	s := testService(t, Options{})
	ctx := core.WithLiveApp(t.Context(), "vela")
	viewer := &core.User{ID: 7}
	tx, err := s.o.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for n := 1; n <= 160; n++ {
		id := fmt.Sprintf("channel-%d", n)
		data, err := json.Marshal(Channel{ID: id, Number: strconv.Itoa(n), Name: id, Kind: "iptv", Enabled: true})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO livetv_channels(id,data) VALUES(?,?)`, id, data); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	// Direct SQL bypasses the lineup commit path; read channel existence as a commit would.
	s.enabled(ctx)
	now := s.o.Now()
	prepare := func() {
		t.Helper()
		s.HomeOnNowRevision(ctx, viewer)
		checked := make(chan struct{})
		s.appAvailability.enqueue(func() { close(checked) })
		<-checked
	}
	read := func() []Channel {
		t.Helper()
		ctx, stats := store.WithQueryStats(ctx)
		channels, _, err := s.HomeOnNow(ctx, viewer, now, now.Add(time.Hour), homeChannelLimit)
		if err != nil {
			t.Fatal(err)
		}
		if stats.MaxRows() > homeChannelLimit || stats.Queries() > 20 {
			t.Fatalf("unbounded Home live read: %d queries, up to %d rows", stats.Queries(), stats.MaxRows())
		}
		return channels
	}

	prepare()
	first := s.HomeOnNowRevision(ctx, viewer)
	if channels := read(); first == "" || len(channels) != homeChannelLimit || channels[0].ID != "channel-1" {
		t.Fatalf("unexpected first Home selection, revision %q, channels %d", first, len(channels))
	}
	if err := s.SavePolicy(ctx, Policy{UserID: viewer.ID, Restricted: true, Channels: []string{"channel-160"}}); err != nil {
		t.Fatal(err)
	}
	prepare()
	if channels := read(); len(channels) != 1 || channels[0].ID != "channel-160" || s.HomeOnNowRevision(ctx, viewer) == first {
		t.Fatalf("Home selection survived a policy change: %+v", channels)
	}
}
