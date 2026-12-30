package app

import (
	"errors"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/cluster"
	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/livetv"
	"github.com/braedonsaunders/ether/internal/livetv/dvr"
	"github.com/braedonsaunders/ether/internal/nodewire"
)

func TestLiveCardRecordingFirst(t *testing.T) {
	ctx := t.Context()
	base := setupTestAppConfigured(t, true, Options{}, func(c *config.Config) { c.Server.InternalAddress = "https://127.0.0.1" })
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	dir := t.TempDir()
	s, err := livetv.New(livetv.Options{DB: base.db, Sealer: base.cfg, Now: clock, Node: "one", Clustered: func() bool { return true }, DVR: func() livetv.DVRSettings { return livetv.DVRSettings{Dir: dir} }})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.ImportSource(ctx, livetv.Source{ID: "only", Name: "Only", LoginPool: true, MaxConnections: 1, Playlist: "#EXTM3U\n#EXTINF:-1,A\nhttp://127.0.0.1:1/a\n#EXTINF:-1,B\nhttp://127.0.0.1:1/b\n"}); err != nil {
		t.Fatal(err)
	}
	channels, err := s.Channels(ctx)
	if err != nil || len(channels) != 2 {
		t.Fatal(err, channels)
	}
	nodes := []cluster.Node{cardMember(t, "one", true), cardMember(t, "two", false)}
	nodes[0].Caps.LiveTVRecorder = s.RecorderTag()
	nodes[1].Caps.LiveTVRecorder = "peer"
	if placeRecordings(nodes[:1]) {
		t.Error("lone server changed")
	}
	nodes[0].Caps.HardwareEncoderWorking = false
	if placeRecordings(nodes) {
		t.Error("servers without a card changed")
	}
	nodes[0].Caps.HardwareEncoderWorking = true
	a := cardServer(t, base, "one", func() []cluster.Node { return nodes })
	a.livetv = s
	a.deployment.guard = &nodewire.Guard{}
	a.deployment.protocol.Store(1)
	a.transcoder = newTestTranscodeManagerForNodeControl(t, true)
	st := dvr.NewStore(base.db, clock)
	job := dvr.Job{UserID: 1, Programme: dvr.Programme{ChannelID: channels[0].ID, Start: now, End: now.Add(time.Hour)}}
	if err := st.InsertJob(ctx, &job); err != nil {
		t.Fatal(err)
	}
	press := func(id string) error {
		_, _, err, handled := a.routeLiveTune(ctx, &core.User{ID: 2}, id, nil, core.ClientCaps{ClientID: "tv"}, "client")
		if !handled {
			return nil
		}
		return err
	}
	if err := press(channels[1].ID); !errors.Is(err, livetv.ErrProviderBusy) {
		t.Errorf("viewer could take the last line during recording admission: %v", err)
	}

	channel := channels[0].ID
	if got := a.preferredRecorder(ctx, channel); got != "one" {
		t.Errorf("idle card preference %q", got)
	}
	nodes[1].Caps.LiveTVInputs = []string{livetv.ViewerRoute("channel", channel)}
	if got := a.preferredRecorder(ctx, channel); got != "two" {
		t.Errorf("watching peer preference %q", got)
	}
	nodes[1].Caps.LiveTVInputs = []string{s.SingleLineHint(ctx, channel)}
	if got := a.preferredRecorder(ctx, channel); got != "two" {
		t.Errorf("one-line peer preference %q", got)
	}
	nodes[1].Draining = true
	if got := a.preferredRecorder(ctx, channel); got != "one" {
		t.Errorf("draining peer selected %q", got)
	}
	nodes[1].Draining = false
	nodes[1].Caps.LiveTVRecorder = ""
	if got := a.preferredRecorder(ctx, channel); got != "" {
		t.Errorf("placement during rollout %q", got)
	}
	if err := press(channels[1].ID); err != nil {
		t.Errorf("changed mixed version behavior: %v", err)
	}
	nodes[1].Caps.LiveTVRecorder = "peer"
	if tag, reserved := s.RecordingRoute(ctx, channel); tag != "" || !reserved {
		t.Errorf("advertised before claim: %q %v", tag, reserved)
	}
	lease, err := st.ClaimLease(ctx, job.ID, "holder", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	nodes[0].Caps.LiveTVRecorder = livetv.ViewerRoute("recorder", "holder")
	if tag, reserved := s.RecordingRoute(ctx, channel); tag != nodes[0].Caps.LiveTVRecorder || !reserved {
		t.Errorf("missing claimed recorder: %q %v", tag, reserved)
	}
	if err := press(channel); !errors.Is(err, livetv.ErrProviderBusy) {
		t.Errorf("viewer passed a starting recorder: %v", err)
	}
	if err := st.ReleaseClaim(ctx, lease); err != nil {
		t.Fatal(err)
	}
	if tag, _ := s.RecordingRoute(ctx, channel); tag != "" {
		t.Errorf("advertised after release: %s", tag)
	}
}
