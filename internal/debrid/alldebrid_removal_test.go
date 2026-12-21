package debrid

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

func TestAllDebridRemovalUsesFreshBaselineAfterPacing(t *testing.T) {
	full := `{"magnets":[]}`
	failed := fmt.Sprintf(`{"magnets":[{"id":777,"hash":%q,"statusCode":7}]}`, testHash)
	uncached := fmt.Sprintf(`{"magnets":[{"id":555,"hash":%q,"ready":false}]}`, testHash)
	for _, tc := range []struct {
		name         string
		list         string
		reply        string
		status       int
		readDelays   []time.Duration
		writeDelay   time.Duration
		uploadStatus int
		pace         bool
		wantLists    int32
		wantSends    int32
		wantDelete   bool
		wantErr      error
	}{
		{name: "after upload pacing", list: full, reply: uncached, pace: true, wantLists: 1, wantSends: 1, wantDelete: true},
		{name: "refresh stale read once", list: full, reply: uncached, readDelays: []time.Duration{3 * time.Second}, wantLists: 2, wantSends: 1, wantDelete: true},
		{name: "both reads stale", list: full, reply: uncached, readDelays: []time.Duration{3 * time.Second, 3 * time.Second}, wantLists: 2, wantSends: 1},
		{name: "baseline expires at transport", list: full, reply: uncached, writeDelay: 3 * time.Second, wantLists: 1, wantSends: 1},
		{name: "missing list", list: `{}`, reply: uncached, wantLists: 1, wantSends: 1},
		{name: "partial list", list: full, reply: uncached, status: http.StatusPartialContent, wantLists: 1, wantErr: ErrListIncomplete},
		{name: "upload only accepted", list: full, reply: uncached, uploadStatus: http.StatusAccepted, wantLists: 1, wantSends: 1},
		{name: "throttled upload not repeated", list: full, uploadStatus: http.StatusTooManyRequests, wantLists: 1, wantSends: 1, wantErr: ErrRateLimited},
		{name: "hash already present as failed", list: failed, reply: uncached, wantLists: 1, wantSends: 1},
		{name: "uncached status absent", list: full, reply: fmt.Sprintf(`{"magnets":[{"id":555,"hash":%q}]}`, testHash), wantLists: 1, wantSends: 1},
		{name: "wrong hash in receipt", list: full, reply: `{"magnets":[{"id":555,"hash":"ffffffffffffffffffffffffffffffffffffffff","ready":false}]}`, wantLists: 1, wantSends: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			start := time.Now()
			var elapsed atomic.Int64
			now := func() time.Time { return start.Add(time.Duration(elapsed.Load())) }
			var lists, uploads, deletes atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				ok := func(data string) { fmt.Fprintf(w, `{"status":"success","data":%s}`, data) }
				switch r.Method + " " + r.URL.Path {
				case "GET /v4.1/magnet/status":
					if r.URL.Query().Get("id") != "" {
						ok(fmt.Sprintf(`{"magnets":{"id":555,"hash":%q,"statusCode":1}}`, testHash))
						return
					}
					i := int(lists.Add(1)) - 1
					if tc.pace && now().Sub(start) < 3*time.Second {
						t.Error("inventory read began before the upload slot opened")
					}
					if i < len(tc.readDelays) {
						elapsed.Add(int64(tc.readDelays[i]))
					}
					if tc.status != 0 {
						w.WriteHeader(tc.status)
					}
					ok(tc.list)
				case "POST /v4/magnet/upload":
					uploads.Add(1)
					if tc.uploadStatus != 0 {
						w.WriteHeader(tc.uploadStatus)
					}
					ok(tc.reply)
				case "POST /v4/magnet/delete":
					if err := r.ParseForm(); err != nil || r.PostForm.Get("id") != "555" {
						t.Errorf("delete did not name uploaded item: %v", err)
					}
					deletes.Add(1)
					ok(`{"message":"Magnet was successfully deleted"}`)
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			opts := fastOpts(srv.URL)
			opts.Now = now
			if tc.writeDelay != 0 {
				opts.HTTPClient = srv.Client()
				transport := opts.HTTPClient.Transport
				opts.HTTPClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
					if r.URL.Path == "/v4/magnet/upload" {
						elapsed.Add(int64(tc.writeDelay))
					}
					return transport.RoundTrip(r)
				})
			}
			p := newAllDebrid(testKey, opts)
			if tc.pace {
				for range 12 {
					p.pace.adds = append(p.pace.adds, start.Add(-57*time.Second))
				}
				p.pace.wait = func(_ context.Context, d time.Duration) error {
					elapsed.Add(int64(d))
					return nil
				}
			}
			db := store.OpenTest(t)
			scope := claimTestScope(db, config.DebridAllDebrid, true)
			req := acquireReq(true)
			req.claims = scope
			acq, err := p.Acquire(t.Context(), req)
			scope.settle(acq, err)
			settleRemovals(t, scope)
			wantErr := tc.wantErr
			if wantErr == nil {
				wantErr = core.ErrNotCached
			}
			if !errors.Is(err, wantErr) || lists.Load() != tc.wantLists || uploads.Load() != tc.wantSends || deletes.Load() != int32(boolInt(tc.wantDelete)) {
				t.Fatalf("lists=%d uploads=%d deletes=%d err=%v", lists.Load(), uploads.Load(), deletes.Load(), err)
			}
			rows := readClaims(t, db)
			if len(rows) != int(tc.wantSends) {
				t.Fatalf("unexpected claims %+v", rows)
			}
			if len(rows) == 1 && ((rows[0].proof == proofADFresh) != tc.wantDelete) {
				t.Fatalf("proof %q, want fresh=%t", rows[0].proof, tc.wantDelete)
			}
			if got := p.pace.adds; len(got) != int(tc.wantSends) {
				t.Fatalf("used %d upload admission slots, want %d", len(got), tc.wantSends)
			}
		})
	}
}
