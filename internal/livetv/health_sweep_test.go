package livetv

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

func TestHealthSweepHidesAndRestores(t *testing.T) {
	now := time.Unix(100, 0)
	prober := &fixtureLiveProber{err: errors.New("offline")}
	s := testService(t, Options{Now: func() time.Time { return now }, Transcoder: prober})
	c := Channel{ID: "ch", Name: "Test", Number: "1", Kind: "iptv", Enabled: true, StreamSources: []StreamSource{
		{ID: "primary", URL: "https://example.invalid/live", Enabled: true},
		{ID: "backup", URL: "plugin://addon/channel/1", Enabled: true},
	}}
	if _, err := s.SaveChannel(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	s.sweepChannels(context.Background())
	cs, err := s.Channels(context.Background())
	if err != nil || len(cs) != 1 || cs[0].Health != "unavailable" {
		t.Fatalf("channels=%+v err=%v", cs, err)
	}
	if s.allowed(context.Background(), &core.User{ID: 123}, cs[0], nil) {
		t.Fatal("unavailable channel visible to viewer")
	}
	if !s.allowed(context.Background(), &core.User{ID: 1, IsOwner: true}, cs[0], nil) {
		t.Fatal("owner cannot see unavailable channel")
	}
	prober.err = nil
	s.sweepChannels(context.Background())
	cs, _ = s.Channels(context.Background())
	if cs[0].Health != "available" || !s.allowed(context.Background(), &core.User{ID: 123}, cs[0], nil) {
		t.Fatalf("not restored: %+v", cs[0])
	}
}

func TestHealthSweepSkipsCappedBackup(t *testing.T) {
	ctx := t.Context()
	s := testService(t, Options{Transcoder: &fixtureLiveProber{err: errors.New("offline")}})
	if _, err := s.o.DB.ExecContext(ctx, `INSERT INTO livetv_sources(id,data) VALUES('capped','{"id":"capped","maxConnections":1}')`); err != nil {
		t.Fatal(err)
	}
	backup := StreamSource{ID: "backup", URL: "https://example.invalid/backup", AuthSourceID: "capped", Enabled: true}
	c := Channel{ID: "ch", Name: "Test", Number: "1", Kind: "iptv", Enabled: true, StreamSources: []StreamSource{backup}}
	if _, err := s.SaveChannel(ctx, c); err != nil {
		t.Fatal(err)
	}
	if s.hasSweepableIPTV(ctx) {
		t.Fatal("capped provider alone woke the sweep")
	}
	c.StreamSources = append([]StreamSource{{ID: "primary", URL: "https://example.invalid/primary", Enabled: true}}, backup)
	c, err := s.SaveChannel(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	if !s.hasSweepableIPTV(ctx) {
		t.Fatal("unlimited primary should be sweepable")
	}
	s.sweepChannels(ctx)
	if got := s.sweepState(c); got != "unchecked" {
		t.Fatalf("failed primary with untested backup: %s", got)
	}
}
