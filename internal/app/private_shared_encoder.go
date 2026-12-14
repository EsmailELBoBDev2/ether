package app

import (
	"context"
	"path/filepath"
	"sync"
	"time"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/transcode"
)

// defaultUnlimitedRemotePoolCap bounds placement pool capacity for full servers
// whose local MaxTranscodes is 0 (unlimited) so placement accounting stays finite.
const defaultUnlimitedRemotePoolCap = 4

// Local interfaces for Slice 1's *transcode.Manager methods so this package
// compiles cleanly both before and after Slice 1 merges.
type workingHardwareReporter interface {
	WorkingHardwareEncoder() bool
}

type remoteSlotAcquirer interface {
	AcquireRemoteSlot(ctx context.Context, onPreempt func()) (func(), error)
}

type localEncodingCounter interface {
	LocalEncodingCount() int
}

type remoteEncodingCounter interface {
	RemoteEncodingCount() int
}

type remoteWorkerBackend interface {
	core.OwnedTranscoder
	SupportsDistributedRequest(core.HLSRequest) bool
	DistributedHardwareEncoder(core.HLSRequest) string
	HWAccel() core.HWAccel
	EncodingCount() int
	Stop(sessionID string)
	UpdateConfig(cfg config.Transcode)
	SetPauseRetention(d time.Duration)
	Close() error
}

type distributedSupportChecker interface {
	SupportsDistributedRequest(core.HLSRequest) bool
	DistributedHardwareEncoder(core.HLSRequest) string
	HWAccel() core.HWAccel
}

func (a *App) localHardwareEncoderWorking() bool {
	if a.transcoder == nil {
		return false
	}
	if a.cfg != nil && a.cfg.Get().Transcode.VideoTranscodingOff() {
		return false
	}
	if r, ok := any(a.transcoder).(workingHardwareReporter); ok {
		return r.WorkingHardwareEncoder()
	}
	hw := a.transcoder.HWAccel()
	return hw.Name != "" && hw.Name != transcode.AccelNone && len(hw.Encoders) > 0
}

func (a *App) localEncodingCount() int {
	if a.transcoder == nil {
		return 0
	}
	if c, ok := any(a.transcoder).(localEncodingCounter); ok {
		return c.LocalEncodingCount()
	}
	return a.transcoder.EncodingCount()
}

func (a *App) localRemoteEncodingCount() int {
	if a.transcoder != nil {
		if c, ok := any(a.transcoder).(remoteEncodingCounter); ok {
			return c.RemoteEncodingCount()
		}
	}
	if a.deployment != nil && a.deployment.sharedEncoder != nil {
		return a.deployment.sharedEncoder.EncodingCount()
	}
	return 0
}

func (a *App) localAcceptingRemoteTranscodes() bool {
	if a.cfg == nil {
		return false
	}
	cfg := a.cfg.Get()
	return cfg.Transcode.AcceptRemoteTranscodes && !cfg.Transcode.VideoTranscodingOff() && a.localHardwareEncoderWorking() && !a.nodeDraining()
}

func (a *App) localVideoEncoderBusy() bool {
	if a.cfg == nil || a.transcoder == nil {
		return false
	}
	limit := a.cfg.Get().Transcode.MaxTranscodes
	if limit <= 0 {
		return false
	}
	return a.localEncodingCount() >= limit
}

func (a *App) fullServerRemotePoolCapacity() int64 {
	limit := 0
	if a.cfg != nil {
		limit = a.cfg.Get().Transcode.MaxTranscodes
	}
	if limit <= 0 {
		limit = defaultUnlimitedRemotePoolCap
	}
	poolCap := limit - a.localEncodingCount()
	if poolCap < 0 {
		poolCap = 0
	}
	return int64(poolCap)
}

func effectiveRemoteWorkerCap(cfg config.Config) int {
	if cfg.Transcode.MaxTranscodes > 0 {
		return cfg.Transcode.MaxTranscodes
	}
	return defaultUnlimitedRemotePoolCap
}

// sharedRemoteEncoder serves remote transcode requests on a full-server node
// while sharing the single local MaxTranscodes budget with a.transcoder and
// lazily creating an isolated private-worker transcode.Manager only when
// AcceptRemoteTranscodes is enabled and a working hardware encoder is present.
type sharedRemoteEncoder struct {
	mu     sync.Mutex
	initMu sync.Mutex
	closed bool
	worker remoteWorkerBackend

	cfgFunc         func() config.Config
	hwWorkingFunc   func() bool
	acquireSlotFunc func(ctx context.Context, onPreempt func()) (func(), error)
	fallbackChecker distributedSupportChecker
	newWorkerFunc   func(cfg config.Config) (remoteWorkerBackend, error)
	onSlotChange    func()
}

func newSharedRemoteEncoder(a *App) *sharedRemoteEncoder {
	s := &sharedRemoteEncoder{
		cfgFunc: func() config.Config {
			if a.cfg == nil {
				return config.Config{}
			}
			return a.cfg.Read()
		},
		hwWorkingFunc: a.localHardwareEncoderWorking,
		onSlotChange:  a.wakePrivateReconcile,
	}
	if a.transcoder != nil {
		s.fallbackChecker = a.transcoder
	}
	s.acquireSlotFunc = func(ctx context.Context, onPreempt func()) (func(), error) {
		if a.transcoder == nil {
			return nil, core.ErrNotAvailable
		}
		if acq, ok := any(a.transcoder).(remoteSlotAcquirer); ok {
			return acq.AcquireRemoteSlot(ctx, onPreempt)
		}
		// Safe fallback before Slice 1's AcquireRemoteSlot is present: check
		// combined local + remote count against MaxTranscodes.
		limit := s.cfgFunc().Transcode.MaxTranscodes
		if limit > 0 && a.localEncodingCount()+s.EncodingCount() >= limit {
			return nil, transcode.ErrTooManyTranscodes
		}
		return func() {}, nil
	}
	s.newWorkerFunc = func(cfg config.Config) (remoteWorkerBackend, error) {
		tc := privateEncoderConfig(cfg, effectiveRemoteWorkerCap(cfg))
		return transcode.New(
			tc,
			a.log.With("component", "private-shared-encoder"),
			transcode.WithMemoryCache(a.memoryCache),
			transcode.WithPauseRetention(cfg.Server.PausedStreamRetention()),
			transcode.WithDecodeStore(a.db),
			transcode.WithCapabilityIdentity(a.clusterNodeID(), a.opts.Version),
			transcode.WithCPULoad(a.transcodeCPUPercent),
			transcode.WithRuntimeDir(filepath.Join(a.opts.DataDir, "tools")),
		)
	}
	if a.cfg != nil {
		a.cfg.Subscribe(func(c config.Config) {
			s.UpdateConfig(c)
			a.wakePrivateReconcile()
		})
	}
	return s
}

func (s *sharedRemoteEncoder) accepting() bool {
	if s == nil || s.cfgFunc == nil || s.hwWorkingFunc == nil {
		return false
	}
	cfg := s.cfgFunc()
	return cfg.Transcode.AcceptRemoteTranscodes && !cfg.Transcode.VideoTranscodingOff() && s.hwWorkingFunc()
}

func (s *sharedRemoteEncoder) currentWorker() remoteWorkerBackend {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	return s.worker
}

func (s *sharedRemoteEncoder) ensureWorker() (remoteWorkerBackend, error) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil, core.ErrNotAvailable
	}
	if s.worker != nil {
		w := s.worker
		s.mu.Unlock()
		return w, nil
	}
	s.mu.Unlock()

	if !s.accepting() {
		return nil, core.ErrNotAvailable
	}

	s.initMu.Lock()
	defer s.initMu.Unlock()

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil, core.ErrNotAvailable
	}
	if s.worker != nil {
		w := s.worker
		s.mu.Unlock()
		return w, nil
	}
	s.mu.Unlock()

	if !s.accepting() || s.newWorkerFunc == nil {
		return nil, core.ErrNotAvailable
	}
	w, err := s.newWorkerFunc(s.cfgFunc())
	if err != nil {
		return nil, err
	}

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		_ = w.Close()
		return nil, core.ErrNotAvailable
	}
	s.worker = w
	s.mu.Unlock()
	return w, nil
}

func (s *sharedRemoteEncoder) checker() distributedSupportChecker {
	if w := s.currentWorker(); w != nil {
		return w
	}
	if s.newWorkerFunc != nil {
		if w, err := s.ensureWorker(); err == nil && w != nil {
			return w
		}
	}
	return s.fallbackChecker
}

func (s *sharedRemoteEncoder) SupportsDistributedRequest(req core.HLSRequest) bool {
	if !s.accepting() {
		return false
	}
	c := s.checker()
	if c == nil || !c.SupportsDistributedRequest(req) {
		return false
	}
	// A full server accepts remote video transcodes only when its hardware
	// encoder can actually encode the request (never silently falling back to
	// CPU for remote peers).
	if req.Decision.EncodesVideo(req.Info) && c.DistributedHardwareEncoder(req) == "" {
		return false
	}
	return true
}

func (s *sharedRemoteEncoder) DistributedHardwareEncoder(req core.HLSRequest) string {
	if !s.accepting() {
		return ""
	}
	c := s.checker()
	if c == nil {
		return ""
	}
	return c.DistributedHardwareEncoder(req)
}

func (s *sharedRemoteEncoder) StartHLSOwned(ctx context.Context, req core.HLSRequest) (core.HLSSession, core.EncoderRetirement, error) {
	if !s.accepting() {
		return nil, nil, core.ErrNotAvailable
	}
	w, err := s.ensureWorker()
	if err != nil {
		return nil, nil, err
	}
	encodesVideo := req.Decision.EncodesVideo(req.Info)
	if encodesVideo && w.DistributedHardwareEncoder(req) == "" {
		return nil, nil, core.ErrNotAvailable
	}
	if !encodesVideo || s.acquireSlotFunc == nil {
		return w.StartHLSOwned(ctx, req)
	}

	sessionID := req.SessionID
	var (
		stateMu     sync.Mutex
		started     bool
		preempted   bool
		releaseOnce sync.Once
		rawRelease  func()
	)
	release := func() {
		releaseOnce.Do(func() {
			if rawRelease != nil {
				rawRelease()
			}
			if s.onSlotChange != nil {
				s.onSlotChange()
			}
		})
	}
	onPreempt := func() {
		stateMu.Lock()
		preempted = true
		isStarted := started
		stateMu.Unlock()
		if isStarted {
			w.Stop(sessionID)
		}
	}

	rawRelease, err = s.acquireSlotFunc(ctx, onPreempt)
	if err != nil {
		return nil, nil, err
	}
	if s.onSlotChange != nil {
		s.onSlotChange()
	}

	stateMu.Lock()
	alreadyPreempted := preempted
	stateMu.Unlock()
	if alreadyPreempted {
		release()
		return nil, nil, transcode.ErrTooManyTranscodes
	}

	hs, token, err := w.StartHLSOwned(ctx, req)
	if err != nil {
		release()
		return nil, nil, err
	}

	stateMu.Lock()
	started = true
	wasPreempted := preempted
	stateMu.Unlock()
	if wasPreempted {
		w.Stop(sessionID)
	}

	if token != nil && token.EncoderDone() != nil {
		go func() {
			<-token.EncoderDone()
			release()
		}()
	} else {
		release()
	}
	return hs, token, nil
}

func (s *sharedRemoteEncoder) HWAccel() core.HWAccel {
	if s == nil {
		return core.HWAccel{Name: transcode.AccelNone}
	}
	if w := s.currentWorker(); w != nil {
		return w.HWAccel()
	}
	if s.fallbackChecker != nil {
		return s.fallbackChecker.HWAccel()
	}
	return core.HWAccel{Name: transcode.AccelNone}
}

func (s *sharedRemoteEncoder) EncodingCount() int {
	if s == nil {
		return 0
	}
	if w := s.currentWorker(); w != nil {
		return w.EncodingCount()
	}
	return 0
}

func (s *sharedRemoteEncoder) UpdateConfig(cfg config.Config) {
	if s == nil {
		return
	}
	if w := s.currentWorker(); w != nil {
		w.UpdateConfig(privateEncoderConfig(cfg, effectiveRemoteWorkerCap(cfg)))
		w.SetPauseRetention(cfg.Server.PausedStreamRetention())
	}
}

func (s *sharedRemoteEncoder) Close() error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	s.closed = true
	w := s.worker
	s.worker = nil
	s.mu.Unlock()
	if w != nil {
		return w.Close()
	}
	return nil
}
