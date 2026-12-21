package playback

import (
	"context"
	"math"
	"slices"
	"sync"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/releasepolicy"
)

const (
	channelTrialClientPrefix = "channel-trial/"
	channelUpgradeFresh      = 2 * time.Minute
	channelUpgradeMedia      = 10 * time.Second
	channelUpgradeReadSpan   = 2 * time.Second
	channelUpgradeReadBytes  = 16 << 20
	channelUpgradeHeadroom   = 1.5
)

type channelUpgradeResolver interface {
	ChannelUpgradeCandidate(context.Context, core.ResolveRequest, core.ChannelSourceUpgrade) (core.Release, bool)
}

type channelUpgradeKey struct{}

type channelUpgrade struct {
	request    core.ChannelSourceUpgrade
	resolution core.Resolution

	mu          sync.Mutex
	stopTrial   func() bool
	revision    string
	path        string
	video       channelDecoderInput
	proof       core.ChannelDecodeProof
	invalid     bool
	sampleStart time.Time
	firstRead   time.Time
	lastRead    time.Time
	bytes       int64
	ranges      []channelReadRange
}

type channelDecoderInput struct {
	codec, profile, pixelFormat, transfer, primaries, space string
	width, height, depth, index, level                      int
	frameRate                                               float64
	dolbyVision                                             bool
}

type channelReadRange struct{ start, end int64 }

var _ core.ChannelUpgradeSource = (*Manager)(nil)

// SetChannelUpgradeLocalPayload wires the app's native local-file opener.
// Sources which need a provider connection remain ineligible until they have
// an atomic spare-slot reservation that yields to normal playback.
func (m *Manager) SetChannelUpgradeLocalPayload(prepare func(context.Context, core.Release) ([]byte, error)) {
	m.mu.Lock()
	m.channelUpgradeLocalPayload = prepare
	m.mu.Unlock()
}

func (m *Manager) channelUpgradeRequest(ctx context.Context, u *core.User, key core.RatingKey, caps core.ClientCaps) (core.ResolveRequest, bool) {
	stored, ok := m.deps.Catalog.(core.StoredTitleLookup)
	if !ok || u == nil || caps.BroadcastBitrateKbps <= 0 || ctx.Err() != nil {
		return core.ResolveRequest{}, false
	}
	title, err := stored.StoredTitle(core.WithCatalogViewer(ctx, u), key)
	return core.ResolveRequest{Title: title, Client: caps, User: u}, err == nil && title != nil
}

func (m *Manager) ChannelKnownHeight(ctx context.Context, u *core.User, key core.RatingKey, caps core.ClientCaps, up core.ChannelSourceUpgrade) (int, bool) {
	req, ok := m.channelUpgradeRequest(ctx, u, key, caps)
	if !ok {
		return 0, false
	}
	if offers, ok := m.deps.Resolver.(channelUpgradeResolver); ok && up.Allowed() {
		if r, ok := offers.ChannelUpgradeCandidate(ctx, req, up); ok {
			if info, probed := m.cachedReleaseProbe(ctx, r); probed && releasepolicy.ChannelUpgradeMediaAllowed(r, r.Name, info, up) {
				v := info.Video()
				return core.ResolutionTier(v.Width, v.Height), true
			}
		}
	}
	if ready, ok := m.deps.Resolver.(interface {
		ReadyChannelRelease(context.Context, core.ResolveRequest) (core.Release, bool)
	}); ok {
		if r, ok := ready.ReadyChannelRelease(ctx, req); ok && r.Info.Height > 0 {
			return r.Info.Height, true
		}
	}
	return 0, false
}

func (m *Manager) PrepareChannelUpgrade(ctx context.Context, u *core.User, key core.RatingKey, caps core.ClientCaps, group string, up core.ChannelSourceUpgrade) (*core.PlaySession, error) {
	resolver, ok := m.deps.Resolver.(channelUpgradeResolver)
	if !ok || !up.Allowed() {
		return nil, core.ErrNotAvailable
	}
	m.mu.Lock()
	prepare := m.channelUpgradeLocalPayload
	m.mu.Unlock()
	req, ok := m.channelUpgradeRequest(ctx, u, key, caps)
	if !ok || prepare == nil {
		return nil, core.ErrNotAvailable
	}
	r, ok := resolver.ChannelUpgradeCandidate(ctx, req, up)
	if !ok {
		return nil, core.ErrNotAvailable
	}
	payload, err := prepare(core.WithCatalogViewer(ctx, u), r)
	if err != nil {
		return nil, err
	}
	if !localPayloadMatchesRelease(payload, r) {
		return nil, core.ErrNotAvailable
	}
	trial := &channelUpgrade{
		request: up,
		resolution: core.Resolution{
			Title: key, Release: r, NZB: payload, HealthVerified: true, ResolvedAt: m.now(),
		},
	}
	caps.BroadcastReadyRelease = ""
	caps.ClientID = channelTrialClientPrefix + randomID(12)
	caps.NoPlaybackTelemetry = true
	ctx = context.WithValue(ctx, channelUpgradeKey{}, trial)
	ps, err := m.prepareChannelRelease(ctx, u, key, caps, group, r.ID)
	if err != nil {
		return nil, err
	}
	trial.mu.Lock()
	trial.stopTrial = context.AfterFunc(ctx, func() { m.Stop(ps.ID) })
	trial.mu.Unlock()
	if err := ctx.Err(); err != nil {
		m.Stop(ps.ID)
		return nil, err
	}
	return ps, nil
}

func (m *Manager) openChannelUpgrade(ctx context.Context, s *session, profile core.QualityProfile, trial *channelUpgrade, admit func(*generation) error) (*generation, error) {
	if !s.exact || s.prefer != trial.resolution.Release.ID || s.ident.key != trial.resolution.Title ||
		s.title == nil || s.caps.BroadcastBitrateKbps <= 0 {
		return nil, core.ErrNotAvailable
	}
	g, err := m.openGeneration(withDeferredGenerationFills(ctx), s, &trial.resolution, func(size int64) core.MediaInfo {
		info := EstimateInfo(s.title, s.caps, profile)
		info.Size = size
		return info
	})
	if err != nil {
		return nil, err
	}
	info := g.infoSnapshot()
	if exceedsRuleHeight(s.caps.QualityRuleMaxHeight, g.res.Release, info) ||
		(s.caps.QualityRuleMaxBitrateKbps > 0 && !fitsRequestedBitrate(g.res.Release, info, s.title, s.caps.QualityRuleMaxBitrateKbps)) ||
		m.hardSubtitleBlocked(ctx, g.res.Release) && m.knownHardSubbed(ctx, g) ||
		probedRequiredAudioRejection(profile, s.title, g.res.Release, info, false) != "" ||
		!trial.bind(g) {
		m.dropGeneration(g)
		return nil, core.ErrNotAvailable
	}
	g.channelUpgrade.Store(trial)
	if admit != nil {
		if err := admit(g); err != nil {
			m.dropGeneration(g)
			return nil, err
		}
	}
	return g, nil
}

// Only this exact generation can be promoted. Local files need a real
// filesystem identity. A streamed link or multi-file source cannot pass.
func (t *channelUpgrade) bind(g *generation) bool {
	info := g.infoSnapshot()
	if !releasepolicy.ChannelUpgradeMediaAllowed(g.res.Release, g.src.Name(), info, t.request) {
		return false
	}
	local, ok := g.src.(core.LocalFileSource)
	if !ok || local.LocalFile() == nil {
		return false
	}
	t.revision = channelUpgradeRevision(g)
	t.path = "local:" + g.res.Release.GUID
	t.video = channelVideoIdentity(info.Video())
	return t.revision != ""
}

func channelUpgradeRevision(g *generation) string {
	return core.SourceRevision(&core.PlaySession{Key: g.sess.ident.key, Source: g.src})
}

func channelVideoIdentity(v *core.StreamInfo) channelDecoderInput {
	if v == nil {
		return channelDecoderInput{}
	}
	return channelDecoderInput{
		codec: v.Codec, profile: v.Profile, pixelFormat: v.PixelFormat,
		transfer: v.ColorTransfer, primaries: v.ColorPrimaries, space: v.ColorSpace,
		width: v.Width, height: v.Height, depth: v.BitDepth, index: v.Index,
		level: v.Level, frameRate: v.FrameRate, dolbyVision: v.DolbyVision,
	}
}

func (m *Manager) channelUpgradeGeneration(id string) *generation {
	s := m.lookup(id)
	if s != nil {
		if g := s.current(); g != nil && g.channelUpgrade.Load() != nil {
			return g
		}
	}
	return nil
}

func (m *Manager) BeginChannelUpgradeSample(id string) bool {
	g := m.channelUpgradeGeneration(id)
	if g == nil {
		return false
	}
	trial := g.channelUpgrade.Load()
	trial.mu.Lock()
	defer trial.mu.Unlock()
	if trial.invalid || !trial.sampleStart.IsZero() {
		return false
	}
	trial.sampleStart = time.Now()
	return true
}

// noteRead tracks unread byte ranges from the local file. Include warm-up
// ranges in the union without counting them toward the sample. The range
// list has a hard bound so a malformed file cannot sustain a fragmented trial.
func (t *channelUpgrade) noteRead(pos, n int64, began, ended time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.invalid || !t.proof.At.IsZero() {
		return
	}
	end := pos + n
	fresh := n
	first, last := 0, 0
	for first < len(t.ranges) && t.ranges[first].end < pos {
		first++
	}
	last = first
	for last < len(t.ranges) && t.ranges[last].start <= end {
		old := t.ranges[last]
		fresh -= max(0, min(end, old.end)-max(pos, old.start))
		last++
	}
	if last > first {
		pos, end = min(pos, t.ranges[first].start), max(end, t.ranges[last-1].end)
	}
	t.ranges = slices.Replace(t.ranges, first, last, channelReadRange{pos, end})
	if len(t.ranges) > 64 {
		t.invalid = true
		return
	}
	if t.sampleStart.IsZero() || began.Before(t.sampleStart) || fresh <= 0 {
		return
	}
	if t.firstRead.IsZero() || began.Before(t.firstRead) {
		t.firstRead = began
	}
	if ended.After(t.lastRead) {
		t.lastRead = ended
	}
	t.bytes += fresh
}

func (m *Manager) ConfirmChannelUpgrade(ctx context.Context, id string, proof core.ChannelDecodeProof) (bool, string) {
	g := m.channelUpgradeGeneration(id)
	if g == nil || !g.acquire() {
		return false, "The source closed before the test finished."
	}
	defer g.release()
	t := g.channelUpgrade.Load()
	t.mu.Lock()
	defer t.mu.Unlock()
	now := time.Now()
	if ctx.Err() != nil || g.ctx.Err() != nil || t.invalid || !t.proof.At.IsZero() || !t.matches(g) {
		return false, "The source changed during the test."
	}
	if reason := t.sampleRejection(g.src.Size(), g.infoSnapshot().Duration, now, proof); reason != "" {
		return false, reason
	}
	if t.stopTrial == nil || !t.stopTrial() {
		return false, "The test was cancelled."
	}
	t.proof = proof
	t.ranges = nil
	return true, ""
}

func (t *channelUpgrade) sampleRejection(size int64, duration time.Duration, now time.Time, proof core.ChannelDecodeProof) string {
	if t.sampleStart.IsZero() || proof.At.Before(t.sampleStart) || proof.At.After(now) ||
		now.Sub(proof.At) >= channelUpgradeFresh || proof.Format == "" || proof.Route == "" ||
		proof.Media < channelUpgradeMedia || proof.Errors != 0 || proof.Speed < channelUpgradeHeadroom ||
		math.IsNaN(proof.Speed) || math.IsInf(proof.Speed, 0) {
		return "The decoder did not pass the channel speed test."
	}
	wall := proof.At.Sub(t.sampleStart)
	if t.lastRead.After(proof.At) || t.bytes < channelUpgradeReadBytes ||
		t.lastRead.Sub(t.firstRead) < channelUpgradeReadSpan || wall < channelUpgradeReadSpan ||
		size <= 0 || duration <= 0 {
		return "Too little fresh data was read during the test."
	}
	rate := float64(t.bytes) / wall.Seconds()
	required := max(float64(size)/duration.Seconds(), float64(t.bytes)/proof.Media.Seconds())
	if rate < channelUpgradeHeadroom*required {
		return "The source did not read fast enough for the channel."
	}
	return ""
}

func (t *channelUpgrade) matches(g *generation) bool {
	info := g.infoSnapshot()
	return g.sess.current() == g && g.sourceFailure() == nil && g.loopbackFailure.Load() == nil &&
		t.path == "local:"+g.res.Release.GUID &&
		t.revision == channelUpgradeRevision(g) && t.video == channelVideoIdentity(info.Video()) &&
		releasepolicy.ChannelUpgradeMediaAllowed(g.res.Release, g.src.Name(), info, t.request)
}

func (m *Manager) ChannelUpgradeCurrent(id string, proof core.ChannelDecodeProof) bool {
	g := m.channelUpgradeGeneration(id)
	if g == nil || !g.acquire() {
		return false
	}
	defer g.release()
	t := g.channelUpgrade.Load()
	t.mu.Lock()
	defer t.mu.Unlock()
	age := time.Since(t.proof.At)
	return !t.invalid && g.ctx.Err() == nil && !t.proof.At.IsZero() &&
		t.proof == proof && age >= 0 && age < channelUpgradeFresh && t.matches(g)
}

func (m *Manager) ChannelUpgradeStalled(id string) {
	g := m.channelUpgradeGeneration(id)
	if g == nil {
		return
	}
	t := g.channelUpgrade.Load()
	t.mu.Lock()
	t.invalid = true
	t.mu.Unlock()
	if observer, ok := m.deps.Resolver.(interface{ ObserveChannelUpgradeStall(core.Release) }); ok {
		observer.ObserveChannelUpgradeStall(g.res.Release)
	}
}
