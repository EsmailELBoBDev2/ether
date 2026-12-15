package debrid

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"testing/synctest"
	"time"

	"github.com/braedonsaunders/ether/internal/clusterbus"
	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/events"
)

func TestKeepClaimTakeover(t *testing.T) {
	db := sharedDB(t)
	hub := clusterbus.NewHub()
	prov := newFakeProvider("realdebrid", newMediaServer(t, 1024), movieFiles(1024))
	a := clusterNodeSvc(t, db, hub.Node("a"), prov, time.Now)
	b := clusterNodeSvc(t, db, hub.Node("b"), prov, time.Now)
	keep := core.WithKeepAdd(t.Context())
	play := core.WithExplicitPlay(keep)
	// No polling allowance. A successful takeover must win the first attempt.
	old := claimWait
	claimWait = 0
	defer func() { claimWait = old }()
	_, drop, err := a.claimAdd(keep, a.active()[0], testHash)
	if err != nil {
		t.Fatal(err)
	}
	defer drop()
	if _, _, err := b.claimAdd(keep, b.active()[0], testHash); !errors.Is(err, errClaimBusy) {
		t.Fatal("Keep stole Keep claim", err)
	}
	_, release, err := b.claimAdd(play, b.active()[0], testHash)
	if err != nil {
		t.Fatal("Play could not take over", err)
	}
	defer release()
	drop()
	if _, _, err := a.claimAdd(play, a.active()[0], testHash); !errors.Is(err, errClaimBusy) {
		t.Fatal("old release cleared Play", err)
	}
	for _, id := range []string{"held", ""} {
		if _, err := db.Exec(`UPDATE debrid_torrents SET torrent_id=?,claimed_by='keep/other',cached=0,checked_at=? WHERE info_hash=?`, id, time.Now().Unix(), testHash); err != nil {
			t.Fatal(err)
		}
		got, _, err := a.claimAdd(play, a.active()[0], testHash)
		if got != id || id == "" && !errors.Is(err, errNotCachedElsewhere) || id != "" && err != nil {
			t.Fatalf("id %q: got %q %v", id, got, err)
		}
	}
}

func TestKeepTorrentFlight(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		svc := NewService(config.Debrid{}, Options{})
		inner := &gatedTorrentInner{entered: make(chan struct{}, 4), release: make(chan struct{})}
		x := NewIndexer(inner, svc)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		fetch := func(ctx context.Context) {
			_, _ = x.fetchTorrent(ctx, core.Release{ID: "same", Protocol: core.ProtocolTorrent})
		}
		go fetch(core.WithKeepAdd(ctx))
		synctest.Wait()
		go fetch(core.WithExplicitPlay(ctx))
		synctest.Wait()
		if x.flights.Len() != 2 {
			t.Error("Play joined blocked Keep")
		}
		go fetch(core.WithExplicitPlay(core.WithKeepAdd(ctx)))
		synctest.Wait()
		if x.flights.Len() != 2 {
			t.Error("explicit Play did not share Play flight")
		}
	})
}

func TestKeepHashTakeover(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := &accountPacer{}
		req := AcquireRequest{InfoHash: testHash}
		gate, playGate := make(chan struct{}), make(chan struct{})
		var leader context.Context
		var late error
		go func() {
			_, late = p.acquireRemembered(core.WithKeepAdd(t.Context()), req, time.Now, func(ctx context.Context, _ AcquireRequest) (*Acquired, error) {
				leader = ctx
				<-gate
				p.writeAnswer(ctx, answerKey{hash: testHash}, learnedAnswer{verdict: answerCold}, time.Now())
				return &Acquired{TorrentID: "old", Added: true}, nil
			})
		}()
		synctest.Wait()
		started := false
		go func() {
			_, err := p.acquireRemembered(core.WithExplicitPlay(core.WithKeepAdd(t.Context())), req, time.Now, func(ctx context.Context, _ AcquireRequest) (*Acquired, error) {
				started = true
				p.writeAnswer(ctx, answerKey{hash: testHash}, learnedAnswer{verdict: answerCached, torrentID: "play"}, time.Now())
				<-playGate
				return &Acquired{TorrentID: "play"}, nil
			})
			if err != nil {
				t.Error(err)
			}
		}()
		synctest.Wait()
		if !started || leader == nil || leader.Err() == nil {
			t.Error("Play did not cancel and replace Keep")
		}
		close(gate)
		synctest.Wait()
		if !errors.Is(late, core.ErrBudgetExhausted) {
			t.Error("late winner", late)
		}
		if got := p.answer(t.Context(), answerKey{hash: testHash}, time.Now()); got.torrentID != "play" {
			t.Error("stale answer", got)
		}
		_, _ = p.acquireRemembered(core.WithKeepAdd(t.Context()), req, time.Now, func(context.Context, AcquireRequest) (*Acquired, error) { t.Error("stale unlock"); return nil, ErrGone })
		close(playGate)
	})
}

func TestKeepYieldEvents(t *testing.T) {
	bus, rec := events.NewTestBus(t)
	s := &Service{opts: Options{Events: bus}}
	e := &entry{}
	e.cfg.Store(&config.DebridProvider{ID: "p", Kind: "torbox"})
	keep := core.WithKeepAdd(t.Context())
	play := core.WithExplicitPlay(keep)
	for _, err := range []error{core.ErrWaitingForSlot, core.ErrBudgetExhausted, fmt.Errorf("%w: %w", errClaimBusy, core.ErrBudgetExhausted), ErrTransient} {
		s.emitAcquisitionFailures(keep, keepRelease(), testHash, []acquisitionFailure{{e, err}})
	}
	s.emitAcquisitionFailures(play, keepRelease(), testHash, []acquisitionFailure{{e, core.ErrBudgetExhausted}, {e, errKeepDispatched}, {e, ErrTransient}})
	rec.Close()
	got := rec.OfType(events.EventProviderDebridFailed)
	if len(got) != 1 {
		t.Fatalf("expected only the real playback failure, got %d", len(got))
	}
}

func TestKeepLateClaim(t *testing.T) {
	db := sharedDB(t)
	hub := clusterbus.NewHub()
	prov := newFakeProvider("realdebrid", newMediaServer(t, 1024), movieFiles(1024))
	prov.cached[testHash] = true
	entered, gate := make(chan struct{}), make(chan struct{})
	prov.acqDelay = 1
	prov.sleep = func(time.Duration) { close(entered); <-gate }
	a := clusterNodeSvc(t, db, hub.Node("a"), prov, time.Now)
	b := clusterNodeSvc(t, db, hub.Node("b"), prov, time.Now)
	old := claimWait
	claimWait = 0
	defer func() { claimWait = old }()
	done := make(chan error, 1)
	go func() { _, err := a.Acquire(core.WithKeepAdd(t.Context()), keepRelease()); done <- err }()
	select {
	case <-entered:
	case err := <-done:
		t.Fatal("Keep did not reach acquire", err)
	}
	_, drop, err := b.claimAdd(core.WithExplicitPlay(t.Context()), b.active()[0], testHash)
	if err != nil {
		t.Error(err)
	}
	defer drop()
	_, err = db.Exec(`UPDATE debrid_torrents SET torrent_id='play' WHERE info_hash=?`, testHash)
	close(gate)
	if err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, core.ErrBudgetExhausted) {
		t.Error("stale result", err)
	}
	var id string
	if err := db.QueryRow(`SELECT torrent_id FROM debrid_torrents WHERE info_hash=?`, testHash).Scan(&id); err != nil || id != "play" {
		t.Fatal("lost Play result", id, err)
	}
}

func TestKeepSentClaim(t *testing.T) {
	db := sharedDB(t)
	hub := clusterbus.NewHub()
	prov := newFakeProvider("realdebrid", newMediaServer(t, 1024), movieFiles(1024))
	a := clusterNodeSvc(t, db, hub.Node("a"), prov, time.Now)
	b := clusterNodeSvc(t, db, hub.Node("b"), prov, time.Now)
	old := claimWait
	claimWait = 0
	defer func() { claimWait = old }()
	keep := context.WithValue(core.WithKeepAdd(t.Context()), keepGuardKey{}, &keepGuard{db: db, provider: "rd", hash: testHash})
	_, drop, err := a.claimAdd(keep, a.active()[0], testHash)
	if err != nil {
		t.Fatal(err)
	}
	defer drop()
	if err := guardDispatch(keep); err != nil {
		t.Fatal(err)
	}
	if _, _, err := b.claimAdd(core.WithExplicitPlay(t.Context()), b.active()[0], testHash); !errors.Is(err, core.ErrPreparing) {
		t.Fatal("no immediate dispatch fence", err)
	}
	if err := guardDispatch(keep); !errors.Is(err, core.ErrBudgetExhausted) {
		t.Fatal("second dispatch", err)
	}
}

func TestKeepSentHash(t *testing.T) {
	db := sharedDB(t)
	scope := claimTestScope(db, "realdebrid", true)
	defer scope.w.close(t.Context())
	p := &accountPacer{identity: "account", answers: &answerStore{db: db}}
	req := AcquireRequest{InfoHash: testHash, claims: scope}
	entered, gate, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		_, err := p.acquireRemembered(core.WithKeepAdd(t.Context()), req, time.Now, func(ctx context.Context, r AcquireRequest) (*Acquired, error) {
			if err := guardDispatch(ctx); err != nil {
				return nil, err
			}
			att := r.claims.begin()
			att.send(ctx)
			close(entered)
			<-gate
			att.ack(claimAnswer{itemID: "late", itemKind: itemTorrent, origin: originCreated, proof: proofStrong})
			return &Acquired{Added: true, TorrentID: "late"}, nil
		})
		done <- err
	}()
	select {
	case <-entered:
	case err := <-done:
		t.Fatal(err)
	}
	play, owner, err := p.lockHash(core.WithExplicitPlay(t.Context()), testHash)
	if err != nil {
		close(gate)
		t.Fatal(err)
	}
	if err := guardDispatch(play); !errors.Is(err, core.ErrPreparing) {
		t.Error("duplicate dispatch allowed", err)
	}
	owner.release()
	// Another Play can arrive while the superseded transport is still
	// returning its receipt. It must not send a second add either.
	play, owner, err = p.lockHash(core.WithExplicitPlay(t.Context()), testHash)
	if err != nil {
		close(gate)
		t.Fatal(err)
	}
	defer owner.release()
	if err := guardDispatch(play); !errors.Is(err, core.ErrPreparing) {
		t.Error("retry duplicated outstanding add", err)
	}
	p.writeAnswer(play, answerKey{hash: testHash}, learnedAnswer{verdict: answerCached, torrentID: "play"}, time.Now())
	close(gate)
	if err := <-done; !errors.Is(err, core.ErrBudgetExhausted) {
		t.Fatal(err)
	}
	flushClaims(t, scope.w)
	if rows := readClaims(t, db); len(rows) != 1 || rows[0].itemID != "late" || rows[0].outcome != "ready" {
		t.Fatal("lost add evidence", rows)
	}
	if got := p.answer(t.Context(), answerKey{hash: testHash}, time.Now()); got.torrentID != "play" {
		t.Fatal(got)
	}
}
