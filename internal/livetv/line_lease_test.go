package livetv

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"os"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/braedonsaunders/ether/internal/store"
)

func savedPlace(t *testing.T, db *sql.DB, holder string) time.Time {
	t.Helper()
	var ms int64
	if err := db.QueryRowContext(t.Context(), "SELECT until_ms FROM livetv_login_slots WHERE holder=?", holder).Scan(&ms); err != nil {
		t.Fatal(err)
	}
	return time.UnixMilli(ms)
}

func TestReadLiveLine(t *testing.T) {
	if os.Getenv(store.TestPostgresEnv) != "" {
		t.Skip("virtual clock uses the in-memory database")
	}
	for _, tc := range []string{"newboot", "peerreturns", "recorderleave", "recordingDBstall", "latefence"} {
		t.Run(tc, func(t *testing.T) {
			db := store.OpenTest(t)
			synctest.Test(t, func(t *testing.T) {
				var capable atomic.Bool
				capable.Store(true)
				o := Options{DB: db, Node: "worker", Alone: func() bool { return false }, Transferable: capable.Load}
				if tc == "recordingDBstall" {
					o.AskRenewal = func(_ context.Context, h []string, span time.Duration) ([]string, time.Duration) { return h, span }
				}
				s := testService(t, o)
				defer s.Close()
				l, cut := placedStream(t, s)
				s.mu.Lock()
				s.sessions["v"] = &session{outputProvider: &providerChange{active: servingProvider{lease: l}}}
				s.mu.Unlock()
				defer func() { s.mu.Lock(); delete(s.sessions, "v"); delete(s.sessions, "r"); s.mu.Unlock() }()
				ctx := t.Context()
				hold := func() time.Duration { return time.Until(savedPlace(t, db, l.holder)) }
				s.ViewerLogin("v")
				synctest.Wait()
				if hold() != 6*time.Second {
					t.Fatal("precondition")
				}
				if tc == "newboot" {
					// A server that starts anew says nothing of who still reads.
					peer := testService(t, Options{DB: db, Node: "peer", Alone: func() bool { return false }})
					defer peer.Close()
					slot, _, err := peer.claimLoginSlot(ctx, l.source, l.login, "peer.second", nil, 1, 0, shortPlaceFor)
					if err != nil {
						t.Fatal(err)
					}
					if slot >= 0 && cut.Err() == nil && l.mayRead() {
						t.Errorf("second server obtained slot %d while first can read", slot)
					}
					return
				}
				if tc == "latefence" {
					conn, err := db.Conn(ctx)
					if err != nil {
						t.Fatal(err)
					}
					defer conn.Close()
					time.Sleep(4100 * time.Millisecond)
					synctest.Wait()
					if cut.Err() == nil {
						t.Error("in-flight input still connected 4.1s after last renewal")
					}
					return
				}
				if tc == "peerreturns" {
					capable.Store(false)
				} else {
					s.mu.Lock()
					s.sessions["r"] = &session{recorder: &dvrRecorder{}}
					s.mu.Unlock()
				}
				if tc == "recordingDBstall" {
					conn, err := db.Conn(ctx)
					if err != nil {
						t.Fatal(err)
					}
					defer conn.Close()
					s.renewNow(ctx)
					if time.Until(l.guard.Load().until) <= shortPlaceFor {
						t.Error("recording join returned still on short guard after peer fallback")
					}
					return
				}
				s.renewNow(ctx)
				synctest.Wait()
				if hold() != 45*time.Second {
					t.Fatal("not on long lease")
				}
				capable.Store(true)
				s.mu.Lock()
				delete(s.sessions, "r")
				s.mu.Unlock()
				// The long hold ages out; nothing shortens it.
				time.Sleep(46 * time.Second)
				synctest.Wait()
				if hold() > 6*time.Second || time.Until(l.guard.Load().until) > 4*time.Second || cut.Err() != nil {
					t.Errorf("capability restored, remaining lease %v, guard %v, cut %v", hold(), time.Until(l.guard.Load().until), cut.Err())
				}
			})
		})
	}
}

func TestReadLiveLostAck(t *testing.T) {
	if os.Getenv(store.TestPostgresEnv) != "" {
		t.Skip("virtual clock uses the in-memory database")
	}
	db := store.OpenTest(t)
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		peer := testService(t, Options{DB: db, Node: "peer", Alone: func() bool { return false }})
		defer peer.Close()
		// The channel hands the only connection between the test and the question.
		held := make(chan *sql.Conn, 1)
		var renewErr, connErr error
		var asked atomic.Bool
		s := testService(t, Options{DB: db, Node: "worker", Alone: func() bool { return false }, AskRenewal: func(c context.Context, holders []string, span time.Duration) ([]string, time.Duration) {
			if asked.CompareAndSwap(false, true) {
				(<-held).Close()
				// The peer writes on its own side, whatever becomes of the question.
				_, _, renewErr = peer.RenewViewerPlaces(context.WithoutCancel(c), "worker", holders, span)
				var again *sql.Conn
				again, connErr = db.Conn(ctx)
				held <- again
			}
			return nil, 0 // peer replied but reply lost, partition continues
		}})
		defer s.Close()
		l, cut := placedStream(t, s)
		conn, err := db.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		held <- conn
		time.Sleep(6900 * time.Millisecond)
		synctest.Wait()
		if !asked.Load() {
			t.Fatal("the other servers were never asked")
		}
		conn = <-held
		if renewErr != nil || connErr != nil {
			t.Fatal(renewErr, connErr)
		}
		conn.Close()
		slot, _, e := peer.claimLoginSlot(ctx, l.source, l.login, "peer.second", nil, 1, 0, shortPlaceFor)
		if e != nil {
			t.Fatal(e)
		}
		if slot >= 0 && cut.Err() == nil && l.mayRead() {
			t.Errorf("lost first ack: second server obtained slot %d, first still reading with %v left", slot, time.Until(l.guard.Load().until))
		}
	})
}

// slowDB answers every query late, each on its own, as a database far away does.
type slowDB struct {
	db    *sql.DB
	delay time.Duration
}

func (d slowDB) Connect(context.Context) (driver.Conn, error) { return d, nil }
func (slowDB) Driver() driver.Driver                          { return nil }
func (slowDB) Close() error                                   { return nil }
func (slowDB) Begin() (driver.Tx, error)                      { return nil, errors.New("not in this test") }
func (slowDB) Prepare(string) (driver.Stmt, error)            { return nil, errors.New("not in this test") }

func (d slowDB) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(d.delay):
	}
	values := make([]any, len(args))
	for i, a := range args {
		values[i] = a.Value
	}
	rows, err := d.db.QueryContext(ctx, query, values...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := &readRows{}
	if out.columns, err = rows.Columns(); err != nil {
		return nil, err
	}
	for rows.Next() {
		row := make([]any, len(out.columns))
		into := make([]any, len(row))
		for i := range row {
			into[i] = &row[i]
		}
		if err := rows.Scan(into...); err != nil {
			return nil, err
		}
		out.rows = append(out.rows, row)
	}
	return out, rows.Err()
}

type readRows struct {
	columns []string
	rows    [][]any
}

func (r *readRows) Columns() []string { return r.columns }
func (r *readRows) Close() error      { return nil }
func (r *readRows) Next(dest []driver.Value) error {
	if len(r.rows) == 0 {
		return io.EOF
	}
	for i, v := range r.rows[0] {
		dest[i] = v
	}
	r.rows = r.rows[1:]
	return nil
}

// Rounds start every second whatever the earlier ones do, so a database that
// takes longer than that to answer never lets the guard run out.
func TestChannelPlaysOnWithASlowDatabase(t *testing.T) {
	if os.Getenv(store.TestPostgresEnv) != "" {
		t.Skip("virtual clock uses the in-memory database")
	}
	db := store.OpenTest(t)
	synctest.Test(t, func(t *testing.T) {
		s := testService(t, Options{DB: db, Node: "worker", Alone: func() bool { return false }})
		defer s.Close()
		l, cut := placedStream(t, s)
		slow := sql.OpenDB(slowDB{db, 2500 * time.Millisecond})
		defer slow.Close()
		synctest.Wait()
		s.loginPool.mu.Lock() // the renew loop takes it before every round
		s.o.DB = slow
		s.loginPool.mu.Unlock()
		for range 200 {
			time.Sleep(100 * time.Millisecond)
			synctest.Wait()
			if cut.Err() != nil || !l.mayRead() {
				t.Fatal("cut a channel whose renewals all arrived, late")
			}
		}
		if left := time.Until(savedPlace(t, db, l.holder)); left <= 0 {
			t.Fatalf("the place ran out: %v", left)
		}
	})
}

// A short write that lands after a saved long one takes nothing back, neither
// from the place nor from the guard.
func TestALateShortWriteKeepsTheLongPlace(t *testing.T) {
	s := testService(t, Options{Node: "worker", Alone: func() bool { return false }})
	l, _ := placedStream(t, s)
	asked := time.Now()
	s.mu.Lock()
	s.sessions["r"] = &session{recorder: &dvrRecorder{}}
	s.mu.Unlock()
	defer func() { s.mu.Lock(); delete(s.sessions, "r"); s.mu.Unlock() }()
	s.renewNow(t.Context())
	place, guard := savedPlace(t, s.o.DB, l.holder), l.guard.Load().until
	held, wrote, err := s.RenewViewerPlaces(t.Context(), "worker", []string{l.holder}, shortPlaceFor)
	if err != nil || wrote != shortPlaceFor || len(held) != 1 {
		t.Fatalf("the late write: %v %v %v", held, wrote, err)
	}
	s.placesWritten([]*loginLease{l}, held, asked, wrote)
	if got := savedPlace(t, s.o.DB, l.holder); got.Before(place) {
		t.Errorf("the place was shortened by %v", place.Sub(got))
	}
	if got := l.guard.Load().until; got.Before(guard) || guard.Sub(asked) < LoginPlaceFor-placeGuardMargin {
		t.Errorf("the guard went from %v to %v after the write", guard.Sub(asked), got.Sub(asked))
	}
}
