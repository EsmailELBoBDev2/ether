package livetv

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/livetv/dvr"
	"github.com/braedonsaunders/ether/internal/store"
)

func dvrOutagePeerPool(t *testing.T, db *sql.DB, address string) *sql.DB {
	t.Helper()
	var schema string
	if err := db.QueryRowContext(t.Context(), "SELECT current_schema()").Scan(&schema); err != nil {
		t.Fatal(err)
	}
	endpoint, err := url.Parse(address)
	if err != nil {
		t.Fatal(err)
	}
	q := endpoint.Query()
	q.Set("search_path", schema)
	endpoint.RawQuery = q.Encode()
	// A recorder needs a query connection while the cleanup lease is held
	// on the separate lock pool.
	peer, _, err := store.OpenWith(t.Context(), store.Options{URL: endpoint.String()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { peer.Close() })
	return peer
}

func TestDVRClusterShutdownWithBufferedPieces(t *testing.T) {
	rawURL := os.Getenv(store.TestPostgresEnv)
	if rawURL == "" {
		t.Skip("requires PostgreSQL")
	}
	ctx := t.Context()
	wire, proxy := newDVRDatabaseWire(t, rawURL)
	db, err := store.OpenTestPostgres(ctx, proxy)
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxIdleConns(0)
	t.Cleanup(func() { db.Close() })
	peerDB := dvrOutagePeerPool(t, db, rawURL)
	mockDVRFreeSpace(t)
	for _, row := range []struct {
		name                string
		withdraw, regranted bool
	}{
		{name: "peer continues after shutdown"},
		{name: "permission withdrawn during shutdown", withdraw: true},
		{name: "permission restored during session close", withdraw: true, regranted: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			now, advance := dvrTestClock()
			start, dir := now(), t.TempDir()
			viewer := &core.User{ID: 7}
			node := func(db *sql.DB) *Service {
				return testService(t, Options{DB: db, Now: now, Clustered: func() bool { return true },
					WorkAllowed: func() bool { return false }, Database: store.NewAvailability(now),
					DVR:       func() DVRSettings { return DVRSettings{Dir: dir, Placed: true} },
					InputUser: func(context.Context) (*core.User, error) { return viewer, nil }})
			}
			first, peer := node(db), node(peerDB)
			if err := first.SavePolicy(ctx, Policy{UserID: viewer.ID, Record: true}); err != nil {
				t.Fatal(err)
			}
			id := strings.ReplaceAll(row.name, " ", "-")
			channel, err := first.SaveChannel(ctx, Channel{ID: id, Name: "Programme", Number: "1", Kind: "iptv",
				Enabled: true, StreamURL: "http://example.invalid/live"})
			if err != nil {
				t.Fatal(err)
			}
			// The real cluster bus tells a peer when the lineup changes.
			peer.LineupWritten(ctx)
			if !peer.Enabled() {
				t.Fatal("the peer did not see the shared channel")
			}
			job := dvr.Job{ID: id, UserID: viewer.ID, Programme: dvr.Programme{
				ID: id, ChannelID: channel.ID, Title: "Programme", Start: start, End: start.Add(8 * time.Second),
			}}
			if err := first.recorder.store.InsertJob(ctx, &job); err != nil {
				t.Fatal(err)
			}
			runCtx, cancel := context.WithCancel(ctx)
			defer cancel()
			defer wire.switchTo("")
			tl := newOwnedTimeline("DVR shutdown", first.logger(), now, 0, nil)
			tl.lastPDT, tl.target = start, 2*time.Second
			publish := func(piece string, n int) {
				tl.mu.Lock()
				defer tl.mu.Unlock()
				tl.publishLocked(&ownedSegment{data: []byte(piece), dur: 2 * time.Second, ext: "ts"},
					start.Add(time.Duration(n)*2*time.Second))
			}
			publish("first|", 1)
			var completedPhase int
			tune := func(s *Service) {
				s.recorder.tune = func(ctx context.Context, _ *core.User, _ string, caps core.ClientCaps, client string) (SessionInfo, error) {
					if s == first {
						s.recorder.mu.Lock()
						r := s.recorder.active[id]
						s.recorder.mu.Unlock()
						r.waitFor = func(ctx context.Context, wait time.Duration) {
							advance(ctx, wait)
							switch completedPhase {
							case 0:
								wire.switchTo("refused")
								first.o.Database.Fail(errors.New("connection refused"))
								publish("second|", 2)
							case 1:
								if r.buffer.bytes != int64(len("second|")) {
									t.Errorf("expected a buffered piece, got %d bytes", r.buffer.bytes)
								}
								wire.switchTo("")
								first.o.Database.OK()
								if row.withdraw {
									if err := peer.SavePolicy(t.Context(), Policy{UserID: viewer.ID}); err != nil {
										t.Error(err)
									}
								}
								if !row.regranted {
									cancel()
								}
							}
							completedPhase++
						}
					}
					release := func() {
						if s == first && row.regranted {
							if err := peer.SavePolicy(t.Context(), Policy{UserID: viewer.ID, Record: true}); err != nil {
								t.Error(err)
							}
						}
					}
					ss := &session{info: SessionInfo{ID: client, Channel: channel, UserID: viewer.ID, StartedAt: now()},
						ctx: ctx, user: *viewer, caps: caps, ready: true, last: now(), owned: &ownedLease{tl: tl, release: release}}
					s.mu.Lock()
					s.sessions[ss.info.ID] = ss
					s.mu.Unlock()
					return ss.info, nil
				}
			}
			tune(first)
			tune(peer)
			first.recorder.startJob(runCtx, id)
			first.wg.Wait()
			if completedPhase < 2 {
				t.Fatal("the first node did not hold a piece through the outage")
			}
			saved, err := peer.recorder.store.RecordingForJob(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			if row.withdraw {
				j, err := peer.recorder.store.Job(ctx, id)
				data, readErr := os.ReadFile(saved.Path)
				if err != nil || readErr != nil || j.Status != dvr.JobPartial || j.Reason != "the viewer can no longer record Live TV" ||
					string(data) != "first|" {
					t.Fatalf("permission denial: status %s, reason %q, file %q, errors %v and %v", j.Status, j.Reason, data, err, readErr)
				}
				return
			}
			if saved.Status != dvr.JobRecording || saved.SizeBytes != int64(len("first|second|")) {
				t.Fatalf("shutdown finalized or lost the checkpoint: status %s, %d bytes", saved.Status, saved.SizeBytes)
			}
			publish("third|", 3)
			publish("fourth|", 4)
			r := &dvrRecorder{d: peer.recorder, job: job, userID: viewer.ID, waitFor: advance}
			defer claimDVRFixture(t, r)()
			r.run(ctx)
			saved, err = peer.recorder.store.RecordingForJob(ctx, id)
			data, readErr := os.ReadFile(saved.Path)
			if err != nil || readErr != nil || saved.Status != dvr.JobCompleted || string(data) != "first|second|third|fourth|" {
				j, jobErr := peer.recorder.store.Job(ctx, id)
				t.Fatalf("peer did not continue the same recording: status %s, reason %q, file %q, errors %v, %v and %v",
					saved.Status, j.Reason, data, err, readErr, jobErr)
			}
		})
	}
}
