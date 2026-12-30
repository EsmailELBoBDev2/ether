package debrid

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/events"
)

func TestPlanAndKeyRefusals(t *testing.T) {
	for _, err := range []error{
		(&realDebrid{}).classify(403, rdError{ErrorCode: 20}),
		adError(403, "MAGNET_MUST_BE_PREMIUM", ""),
		adError(403, "FREE_TRIAL_LIMIT_REACHED", ""),
		dlClassify(403, dlEnvelope{Error: "notFreeHost"}),
		ocClassify(200, ocError{NotAvailable: "cloud"}),
		(&torBox{}).classify(403, tbEnvelope{Detail: "Not available on your plan"}),
	} {
		if !errors.Is(err, errPlan) || !errors.Is(err, ErrAuth) || strings.Contains(err.Error(), ErrAuth.Error()) {
			t.Errorf("expected a plan refusal: %v", err)
		}
	}
	for _, err := range []error{
		(&realDebrid{}).classify(403, rdError{ErrorCode: 8}),
		adError(403, "AUTH_BAD_APIKEY", ""),
		dlClassify(403, dlEnvelope{Error: "expired_token"}),
		ocClassify(200, ocError{Error: "NOAUTH"}),
		(&torBox{}).classify(403, tbEnvelope{Error: "NO_AUTH"}),
	} {
		if errors.Is(err, errPlan) || !errors.Is(err, ErrAuth) {
			t.Errorf("expected a credential refusal: %v", err)
		}
	}
}

func TestHeldItemDoesNotProvePlanAccess(t *testing.T) {
	p := adServer(t, &fakeAD{held: []fakeADMagnet{{777, 4}}})
	// The upload checks the list first and can finish without sending an add.
	acq, err := p.Acquire(t.Context(), acquireReq(true))
	if err != nil || acq.Added || acq.TorrentID != "777" {
		t.Fatalf("held item: %+v %v", acq, err)
	}
	if p.pace.planAccess.Load() != 0 {
		t.Fatal("reading the list was counted as a paid request")
	}
}

func TestPlanRefusalNeedsPaidRequestToRecover(t *testing.T) {
	var renewed atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/torrents/checkcached":
			fmt.Fprint(w, `{"success":true,"data":{}}`)
		case "/torrents/requestdl":
			if renewed.Load() {
				fmt.Fprint(w, `{"success":true,"data":"https://media.example/file"}`)
				return
			}
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"success":false,"error":"PLAN_REQUIRED","detail":"Upgrade needed"}`)
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	bus := events.NewBus(events.BusOptions{})
	defer bus.Close()
	sub := bus.Subscribe(events.SubscriptionOptions{Patterns: []string{events.EventProviderAuthRejected, events.EventProviderServiceRecovered}})
	now := time.Unix(1700000000, 0)
	opts := fastOpts(server.URL)
	opts.Now = func() time.Time { return now }
	p := newTorBox(testKey, opts)
	cfg := config.DebridProvider{ID: "cloud", Kind: p.Kind(), Enabled: true, APIKey: testKey}
	s := NewService(config.Debrid{Providers: []config.DebridProvider{cfg}}, Options{
		Events: bus, Now: opts.Now,
		NewProvider: func(config.DebridProvider, ProviderOptions) (Provider, error) { return p, nil },
	})
	e := s.active()[0]
	link := func() error {
		_, err := p.Link(t.Context(), Handle{TorrentID: "2", FileID: "1"})
		s.observe(e, err)
		return err
	}
	for range 3 {
		if err := link(); !errors.Is(err, ErrAuth) {
			t.Fatal(err)
		}
		now = now.Add(authBackoff + time.Second)
		if err := e.blocked(now); err != nil {
			t.Fatalf("cannot retry: %v", err)
		}
		s.CheckCached(t.Context(), []string{testHash})
		s.observe(e, core.ErrNotCached)
		s.observe(e, nil) // an item found locally
		if st := s.Stats()[0]; st.State != "auth_failed" || st.AuthReason != events.ProviderAuthPlan || st.BackoffUntil != nil {
			t.Errorf("a cache answer cleared a refused plan")
		}
	}
	renewed.Store(true)
	if err := link(); err != nil || e.state != "" {
		t.Fatalf("link after renewal: state=%q err=%v", e.state, err)
	}
	sub.Unsubscribe()
	var changes []string
	for ev := range sub.C() {
		if ev.Type == events.EventProviderAuthRejected {
			p, err := events.DecodePayload[events.ProviderAuthRejectedPayload](ev)
			if err != nil || p.Reason != events.ProviderAuthPlan {
				t.Fatalf("missing plan reason: %+v, %v", p, err)
			}
		}
		changes = append(changes, ev.Type)
	}
	if len(changes) != 2 || changes[0] != events.EventProviderAuthRejected || changes[1] != events.EventProviderServiceRecovered {
		t.Fatalf("want one outage followed by one recovery, got %v", changes)
	}
}

// The saved account can prove renewal while playback is still paused. A
// successful account lookup on a free plan or an unsaved key cannot.
func TestPaidAccountTestEndsPlanPause(t *testing.T) {
	now := time.Unix(1700000000, 0)
	cfg := config.DebridProvider{ID: "account", Kind: config.DebridPremiumize, APIKey: testKey, Enabled: true}
	account := &quotaFakeProvider{}
	s := NewService(config.Debrid{Providers: []config.DebridProvider{cfg}}, Options{
		Now:         func() time.Time { return now },
		NewProvider: func(config.DebridProvider, ProviderOptions) (Provider, error) { return account, nil },
	})
	e := s.active()[0]
	s.observe(e, errPlan)
	if err := s.Test(t.Context(), cfg); err == nil || !errors.Is(e.blocked(now), errPlan) {
		t.Fatalf("free account: %v, state %q", err, e.state)
	}
	account.acc.Premium = true
	draft := cfg
	draft.APIKey = "draft"
	if err := s.Test(t.Context(), draft); err != nil || !errors.Is(e.blocked(now), errPlan) {
		t.Fatalf("another key: %v, state %q", err, e.state)
	}
	if err := s.Test(t.Context(), cfg); err != nil || e.blocked(now) != nil || s.Stats()[0].State != "ok" {
		t.Fatalf("renewed account still paused: %v, state %q", err, e.state)
	}
}
