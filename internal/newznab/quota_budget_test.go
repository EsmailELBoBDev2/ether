package newznab

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/safefetch"
	"github.com/braedonsaunders/ether/internal/store"
)

func TestUnsentRequestReturnsItsBudgetSlot(t *testing.T) {
	ctx := t.Context()
	db, err := store.OpenMemory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cfg := testConfig("https://indexer.example")
	cfg.DailyLimit = 1
	served := false
	c := New(cfg, db, Options{UnguardedTransportForTests: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if !served {
			return nil, safefetch.ErrBlocked
		}
		return &http.Response{StatusCode: http.StatusOK, Request: req, Body: io.NopCloser(strings.NewReader("<caps/>"))}, nil
	})})
	if _, err := c.fetchCaps(ctx); !errors.Is(err, safefetch.ErrBlocked) {
		t.Fatalf("blocked request: %v", err)
	}
	if r, err := c.Remaining(ctx); err != nil || r.HitsUsed != 0 || r.HitsRemaining != 1 {
		t.Fatalf("budget after local refusal: %+v, %v", r, err)
	}
	served = true
	if _, err := c.fetchCaps(ctx); err != nil {
		t.Fatal(err)
	}
	if r, err := c.Remaining(ctx); err != nil || r.HitsUsed != 1 || r.HitsRemaining != 0 {
		t.Fatalf("budget after a sent request: %+v, %v", r, err)
	}
}

func TestServiceUsageReconcilesAcrossClients(t *testing.T) {
	ctx := t.Context()
	db, err := store.OpenMemory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cfg := testConfig("https://indexer.example")
	clock := &fakeClock{t: time.Date(2026, 12, 14, 23, 0, 0, 0, time.UTC)}
	opts := Options{Now: clock.now}
	c := New(cfg, db, opts)
	for i := 0; i < 8; i++ {
		if err := c.reserve(ctx, "hit"); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.reserve(ctx, "grab"); err != nil {
		t.Fatal(err)
	}
	c.noteAPILimit(ctx, []byte(`<newznab:apilimits apimax="8" grabmax="6" apicurrent="2" grabcurrent="1"/>`))
	peer := New(cfg, db, opts)
	if r, err := peer.Remaining(ctx); err != nil || r.HitsUsed != 8 || r.HitsRemaining != 6 || r.GrabsRemaining != 5 {
		t.Fatalf("first account report: %+v, %v", r, err)
	}
	if err := peer.reserve(ctx, "hit"); err != nil {
		t.Fatalf("local usage should not exhaust the service allowance: %v", err)
	}
	bg := core.WithIndexerPurpose(ctx, core.IndexerPurposeFeed)
	if err := peer.reserve(bg, "grab"); err != nil {
		t.Fatalf("an API allowance must not charge downloads: %v", err)
	}
	peer.noteAPILimit(ctx, []byte(`{"apilimits":{"@attributes":{"apicurrent":"0"}}}`))
	if r, err := c.Remaining(ctx); err != nil || r.HitsRemaining != 8 || r.GrabsRemaining != 4 {
		t.Fatalf("service reset and partial report: %+v, %v", r, err)
	}
	clock.add(time.Hour)
	if r, err := c.Remaining(ctx); err != nil || r.HitsUsed != 0 || r.HitsRemaining != 8 || r.GrabsRemaining != 6 {
		t.Fatalf("UTC day rollover: %+v, %v", r, err)
	}
}

func TestManualProbeContactsServiceWithLocalCapAndPause(t *testing.T) {
	ctx := t.Context()
	db, err := store.OpenMemory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cfg := testConfig("https://indexer.example")
	cfg.DailyLimit = 1
	requests := 0
	rejected := false
	opts := Options{
		testDB: db,
		UnguardedTransportForTests: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			requests++
			body := "<caps/>"
			if req.URL.Query().Get("t") == "search" {
				body = "<rss><channel/></rss>"
				if rejected {
					body = `<error code="500" description="API limit reached"/>`
				}
			}
			return &http.Response{StatusCode: http.StatusOK, Request: req, Body: io.NopCloser(strings.NewReader(body))}, nil
		}),
	}
	c := New(cfg, db, opts)
	if err := c.reserve(ctx, "hit"); err != nil {
		t.Fatal(err)
	}
	_ = c.recordRateLimit(ctx, "60", core.ErrBudgetExhausted)
	if err := TestWithOptions(ctx, cfg, opts); err != nil || requests != 2 {
		t.Fatalf("manual check reached service %d times: %v", requests, err)
	}
	if r, err := c.Remaining(ctx); err != nil || r.HitsUsed != 3 || r.HitsRemaining != 0 {
		t.Fatalf("budget after the manual check: %+v, %v", r, err)
	}
	rejected = true
	if err := TestWithOptions(ctx, cfg, opts); err == nil || !strings.Contains(err.Error(), "daily API limit") || requests != 4 {
		t.Fatalf("service refusal after %d requests: %v", requests, err)
	}
}
