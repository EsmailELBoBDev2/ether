package livetv

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/transcode"
)

// The baseline is the floor every upgrade is compared with: these values are
// what library channels have always sent.
func TestLibraryBaselineRendition(t *testing.T) {
	for _, tc := range []struct {
		hardware             bool
		maxHeight, maxKbps   int
		wantHeight, wantKbps int
	}{
		{false, 0, 0, 720, 3000}, {false, 2160, 0, 720, 3000}, {false, 1080, 3000, 720, 3000},
		{false, 0, 2500, 480, 2500}, {false, 0, 2000, 480, 2000}, {false, 480, 0, 480, 1500},
		{false, 576, 0, 480, 1500}, {false, 480, 1000, 480, 1000},
		{true, 0, 0, 1080, 6000}, {true, 0, 6000, 1080, 6000}, {true, 0, 4000, 720, 4000},
		{true, 720, 0, 720, 3000}, {true, 720, 2000, 480, 2000}, {true, 480, 0, 480, 1500},
	} {
		caps := core.ClientCaps{MaxHeight: tc.maxHeight, MaxBitrateKbps: tc.maxKbps}
		if h, kbps := baselineRendition(tc.hardware, caps); h != tc.wantHeight || kbps != tc.wantKbps {
			t.Errorf("hardware=%v caps %d/%d: %dp %d kbps, want %dp %d kbps", tc.hardware, tc.maxHeight, tc.maxKbps, h, kbps, tc.wantHeight, tc.wantKbps)
		}
	}
}

func TestLibraryUpgradeKeepsLimitedViewersOnTheirBaseline(t *testing.T) {
	p := libraryPicture{height: 1080, kbps: 8000, upgraded: true}
	type rendition struct{ height, kbps int }
	seen := map[rendition]bool{}
	for _, tc := range []struct {
		maxHeight, maxKbps int
		want               rendition
	}{
		{0, 0, rendition{1080, 8000}}, {1080, 8000, rendition{1080, 8000}},
		{0, 5000, rendition{720, 3000}}, {720, 0, rendition{720, 3000}}, {0, 3000, rendition{720, 3000}},
		{0, 2500, rendition{480, 2500}}, {0, 2000, rendition{480, 2000}},
	} {
		h, kbps := p.rendition(core.ClientCaps{MaxHeight: tc.maxHeight, MaxBitrateKbps: tc.maxKbps})
		if (rendition{h, kbps}) != tc.want {
			t.Errorf("caps %d/%d: %dp %d kbps, want %+v", tc.maxHeight, tc.maxKbps, h, kbps, tc.want)
		}
		seen[rendition{h, kbps}] = true
	}
	// Three baseline encoders, plus the upgrade's own.
	if len(seen) != 4 {
		t.Fatalf("viewers need %d encoders, want 4: %v", len(seen), seen)
	}
}

type pictureTranscoder struct {
	fakeContinuousTranscoder
	hw       core.HWAccel
	cores    float64 // CPU allowance
	known    bool
	full     bool // on-demand playback holds the processor
	reserved atomic.Int32
}

func (p *pictureTranscoder) HWAccel() core.HWAccel { return p.hw }
func (p *pictureTranscoder) ContinuousBudget() (float64, bool) {
	return p.cores * .6, p.hw.Name != "none"
}
func (p *pictureTranscoder) ContinuousBudgetKnown() bool { return p.known }
func (p *pictureTranscoder) ReserveChannelWork(transcode.ChannelWork) (*transcode.ChannelGrant, error) {
	if p.full {
		return nil, transcode.ErrNoChannelCapacity
	}
	p.reserved.Add(1)
	return &transcode.ChannelGrant{}, nil
}

func TestNewLibraryPicture(t *testing.T) {
	software := core.HWAccel{Name: "none"}
	nvenc := core.HWAccel{Name: transcode.AccelNVENC, Encoders: []string{"h264_nvenc"}}
	decodeOnly := core.HWAccel{Name: transcode.AccelVAAPI, Encoders: []string{"hevc_vaapi"}}
	for _, tc := range []struct {
		name         string
		hw           core.HWAccel
		cores        float64
		known        bool
		upgrades     bool
		channels     int // software 1080p library channels already running
		height, kbps int
		limit        core.ChannelPictureLimit
	}{
		{"upgrades off, processor", software, 64, true, false, 0, 720, 3000, core.ChannelPictureProcessor},
		{"upgrades off, hardware", nvenc, 64, true, false, 0, 1080, 6000, core.ChannelPictureUntested},
		{"2 processors", software, 2, true, true, 0, 720, 3000, core.ChannelPictureProcessor},
		{"4 processors", software, 4, true, true, 0, 720, 5000, core.ChannelPictureProcessor},
		{"8 processors", software, 8, true, true, 0, 1080, 8000, core.ChannelPictureUntested},
		{"8 processors, second channel", software, 8, true, true, 1, 720, 5000, core.ChannelPictureProcessor},
		{"16 processors, second channel", software, 16, true, true, 1, 1080, 8000, core.ChannelPictureUntested},
		{"incomplete processor limit", software, 64, false, true, 0, 720, 3000, core.ChannelPictureProcessor},
		{"hardware", nvenc, 4, true, true, 0, 1080, 8000, core.ChannelPictureUntested},
		{"hardware without an H.264 encoder", decodeOnly, 64, true, true, 0, 1080, 6000, core.ChannelPictureProcessor},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := testService(t, Options{Transcoder: &pictureTranscoder{hw: tc.hw, cores: tc.cores, known: tc.known}})
			s.broadcasts.outputs = map[broadcastKey]*broadcast{}
			for n := range tc.channels {
				s.broadcasts.outputs[broadcastKey{channelID: string(rune('a' + n))}] = &broadcast{
					format: transcode.RawFormat{Width: 1920, Height: 1080, FPSNum: 30, FPSDen: 1}}
			}
			p := s.newLibraryPicture(tc.upgrades)
			s.broadcasts.outputs = nil
			baseHeight, baseKbps := baselineFull(tc.hw.Name != "none")
			if p.height != tc.height || p.kbps != tc.kbps || p.limit != tc.limit || p.reason == "" || p.upgraded != (p.height != baseHeight || p.kbps != baseKbps) {
				t.Fatalf("picture = %+v, want %dp %d kbps, limit %q", p, tc.height, tc.kbps, tc.limit)
			}
		})
	}
}

// The source limit is the baseline's even when the working picture is larger.
func TestUpgradedPictureKeepsTheBaselineSourceLimit(t *testing.T) {
	p := &scheduleBroadcastPlanner{sourceKbps: 3000, format: transcode.RawFormat{Width: 1920, Height: 1080}}
	if caps := p.programmeCaps(); caps.BroadcastBitrateKbps != 3000 || caps.MaxBitrateKbps != 3000 {
		t.Fatalf("source limit = %d/%d kbps, want 3000", caps.BroadcastBitrateKbps, caps.MaxBitrateKbps)
	}
}

func TestChannelPictureReportsWhatIsSent(t *testing.T) {
	s := testService(t, Options{})
	b := &broadcast{ctx: context.Background(), format: transcode.RawFormat{Width: 1920, Height: 1080},
		picture: libraryPicture{height: 1080, kbps: 6000, limit: core.ChannelPictureUntested, reason: "full"},
		renditions: map[string]*broadcastRendition{
			"full": {height: 1080, encoder: publishedEncoder{height: 1080, kbps: 5800}}, "small": {height: 480, viewers: 1, encoder: publishedEncoder{height: 480, kbps: 1400}}}}
	s.broadcasts.outputs = map[broadcastKey]*broadcast{{channelID: "c"}: b}
	defer func() { s.broadcasts.outputs = nil }()
	if got, ok := s.ChannelPicture("c"); !ok || got.Height != 480 || got.BitrateKbps != 1400 || got.Limit != core.ChannelPictureViewer {
		t.Fatalf("limited viewer: %+v %v", got, ok)
	}
	b.renditions["full"].viewers = 1
	if got, ok := s.ChannelPicture("c"); !ok || got.Height != 1080 || got.BitrateKbps != 5800 || got.Reason != "full" {
		t.Fatalf("full viewer: %+v %v", got, ok)
	}
	if _, ok := s.ChannelPicture("other"); ok {
		t.Fatal("reported a channel that is not running")
	}
}

type publishedEncoder struct {
	transcode.ContinuousEncoder
	height, kbps int
}

func (e publishedEncoder) Segments() transcode.SegmentIndex {
	return publishedIndex{height: e.height, kbps: e.kbps}
}

type publishedIndex struct {
	transcode.SegmentIndex
	height, kbps int
}

func (i publishedIndex) PublishedKbps() int              { return i.kbps }
func (i publishedIndex) Format() (string, int, int, int) { return "", 0, i.height, 0 }

func TestEveryPictureLimitHasAReason(t *testing.T) {
	for _, limit := range []core.ChannelPictureLimit{
		core.ChannelPictureUnlimited, core.ChannelPictureProcessor, core.ChannelPictureGraphics,
		core.ChannelPictureUntested, core.ChannelPictureMemory, core.ChannelPictureSource,
		core.ChannelPictureViewer, core.ChannelPictureBusy, core.ChannelPictureNextStart,
	} {
		if pictureReason(limit, 1080) == "" {
			t.Errorf("limit %q has no reason", limit)
		}
	}
}

// A re-detected graphics card between choosing the picture and starting the
// output must not widen the source limit.
func TestPictureKeepsTheHostItStartedOn(t *testing.T) {
	tc := &pictureTranscoder{hw: core.HWAccel{Name: "none"}, cores: 8, known: true}
	s := testService(t, Options{Transcoder: tc})
	p := s.newLibraryPicture(false)
	tc.hw = core.HWAccel{Name: transcode.AccelNVENC, Encoders: []string{"h264_nvenc"}}
	if _, kbps := baselineFull(p.hardware); kbps != 3000 {
		t.Fatalf("source limit after a new detection = %d, want 3000", kbps)
	}
	if h, kbps := p.rendition(core.ClientCaps{}); h != 720 || kbps != 3000 {
		t.Fatalf("rendition after a new detection = %dp %d", h, kbps)
	}
}

func TestChannelPictureCoversEveryOutput(t *testing.T) {
	s := testService(t, Options{})
	output := func(published int) *broadcast {
		return &broadcast{ctx: context.Background(), format: transcode.RawFormat{Width: 1280, Height: 720},
			picture:    libraryPicture{height: 720, kbps: 3000, limit: core.ChannelPictureProcessor, reason: "processor"},
			renditions: map[string]*broadcastRendition{"r": {height: 720, viewers: 1, encoder: publishedEncoder{height: published, kbps: 2900}}}}
	}
	defer func() { s.broadcasts.outputs = nil }()
	s.broadcasts.outputs = map[broadcastKey]*broadcast{{channelID: "personal", viewerID: 7}: output(720), {channelID: "recovery", recoveryID: "x"}: output(720)}
	for _, id := range []string{"personal", "recovery"} {
		if got, ok := s.ChannelPicture(id); !ok || got.Height != 720 || got.BitrateKbps != 2900 {
			t.Fatalf("%s: %+v %v", id, got, ok)
		}
	}
	s.broadcasts.outputs = map[broadcastKey]*broadcast{{channelID: "enhanced"}: output(1440)}
	if got, _ := s.ChannelPicture("enhanced"); got.Height != 1440 || got.Reason != "processor" {
		t.Fatalf("enhanced output: %+v, want the published 1440p", got)
	}
}

func TestChannelPictureSkipsDepartedPersonalOutput(t *testing.T) {
	s := testService(t, Options{})
	departed := &broadcast{
		picture: libraryPicture{height: 1080, limit: core.ChannelPictureUntested, reason: "full"},
		renditions: map[string]*broadcastRendition{
			"full": {height: 1080, encoder: publishedEncoder{height: 1080, kbps: 5800}},
		},
	}
	small := &broadcastRendition{height: 480, viewers: 1, encoder: publishedEncoder{height: 480, kbps: 1400}}
	active := &broadcast{
		picture:    libraryPicture{height: 1080},
		renditions: map[string]*broadcastRendition{"small": small},
	}
	s.broadcasts.outputs = map[broadcastKey]*broadcast{
		{channelID: "personal", viewerID: 7}: departed,
		{channelID: "personal", viewerID: 8}: active,
	}
	defer func() { s.broadcasts.outputs = nil }()
	if got, ok := s.ChannelPicture("personal"); !ok || got.Height != 480 || got.BitrateKbps != 1400 || got.Limit != core.ChannelPictureViewer {
		t.Fatalf("active picture: %+v %v", got, ok)
	}
	active.mu.Lock()
	small.viewers = 0
	active.mu.Unlock()
	if got, ok := s.ChannelPicture("personal"); ok || got.Height != 0 {
		t.Fatalf("idle picture: %+v %v", got, ok)
	}
}

type noGraphicsTranscoder struct{ pictureTranscoder }

func (*noGraphicsTranscoder) NoGraphicsFound() bool { return true }

func TestProcessorReasonMentionsAMissingCardOnlyWhenKnown(t *testing.T) {
	if p := testService(t, Options{Transcoder: &pictureTranscoder{hw: core.HWAccel{Name: "none"}, cores: 4, known: true}}).newLibraryPicture(false); p.reason != pictureOnProcessor {
		t.Fatalf("reason = %q", p.reason)
	}
	if p := testService(t, Options{Transcoder: &noGraphicsTranscoder{pictureTranscoder{hw: core.HWAccel{Name: "none"}, cores: 4, known: true}}}).newLibraryPicture(false); p.reason != pictureNoGraphics {
		t.Fatalf("reason without a card = %q", p.reason)
	}
}

func TestSoftware1080pNeedsItsReservation(t *testing.T) {
	tc := &pictureTranscoder{hw: core.HWAccel{Name: "none"}, cores: 16, known: true, full: true}
	if p := testService(t, Options{Transcoder: tc}).newLibraryPicture(true); p.height != 720 || p.grant != nil {
		t.Fatalf("picture without a reservation = %+v", p)
	}
}

// Viewers tuning one cold channel together share the picture reserved for it.
func TestColdLibraryTunesShareOneReservation(t *testing.T) {
	runner := &mvSeqRunner{segment: 2 * time.Second, readyIndex: true}
	tc := &pictureTranscoder{hw: core.HWAccel{Name: "none"}, cores: 16, known: true}
	tc.runner = runner
	s := testService(t, Options{Transcoder: tc})
	c, err := s.SaveChannel(t.Context(), Channel{Name: "Cold", Number: "92", Kind: "virtual", OffAir: true, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	caps := []core.ClientCaps{{}, {}, {MaxBitrateKbps: 3000}, {MaxBitrateKbps: 2500}, {MaxBitrateKbps: 2000}}
	viewers := make([]*session, len(caps))
	errs := make([]error, len(caps))
	var wg sync.WaitGroup
	for n := range caps {
		viewers[n] = &session{info: SessionInfo{ID: string(rune('a' + n)), Channel: c}, user: core.User{ID: 1, IsOwner: true}, caps: caps[n]}
		wg.Go(func() { errs[n] = s.startBroadcast(t.Context(), viewers[n]) })
	}
	wg.Wait()
	sent := map[[2]int]int{}
	for n, err := range errs {
		if err != nil {
			t.Fatalf("viewer %d: %v", n, err)
		}
		defer viewers[n].broadcast.close()
		if viewers[n].broadcast.broadcast != viewers[0].broadcast.broadcast {
			t.Fatal("viewers of one channel got separate outputs")
		}
	}
	runner.mu.Lock()
	for _, req := range runner.requests {
		sent[[2]int{req.Decision.MaxHeight, req.Decision.BitrateKbps}]++
		if req.Source.Height != 1080 {
			t.Errorf("working picture %dp, want 1080p", req.Source.Height)
		}
	}
	runner.mu.Unlock()
	want := map[[2]int]int{{1080, 8000}: 1, {720, 3000}: 1, {480, 2500}: 1, {480, 2000}: 1}
	if len(sent) != len(want) || tc.reserved.Load() != 1 {
		t.Fatalf("encoders %v with %d reservations, want %v with one", sent, tc.reserved.Load(), want)
	}
	for rendition := range want {
		if sent[rendition] != 1 {
			t.Fatalf("encoders %v, want %v", sent, want)
		}
	}
}
