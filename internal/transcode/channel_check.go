package transcode

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/hoststat"
)

// ChannelSpeedNeeded is how much faster than real time a picture must be made
// before a channel uses it.
const ChannelSpeedNeeded = 1.4

// channelCheckVersion changes when the measured pipeline does, so a stored
// result is measured again after an update.
const channelCheckVersion = 2

// channelCheckFormat changes when the stored result's layout does.
const channelCheckFormat = 1

// ChannelTier is one measured channel picture at 30 fps.
type ChannelTier struct {
	Codec   string  `json:"codec"`
	Height  int     `json:"height"`
	Backend string  `json:"backend"` // what really encoded it
	Speed   float64 `json:"speed"`   // times real time
	Cores   float64 `json:"cores"`   // processor cores used per second of picture
}

// ChannelCapability is this server's stored channel check.
type ChannelCapability struct {
	Tiers []ChannelTier `json:"tiers"`
	Cores float64       `json:"cores"` // processor allowance it was measured with
	// Sessions is how many encodes the graphics driver runs at once; 0 when it
	// sets no limit.
	Sessions int `json:"sessions,omitempty"`
}

// Tier returns the result for one picture height.
func (c ChannelCapability) Tier(codec string, height int) (ChannelTier, bool) {
	for _, t := range c.Tiers {
		if t.Codec == codec && t.Height == height {
			return t, true
		}
	}
	return ChannelTier{}, false
}

// ChannelVerdict is what the stored check says about one picture height.
type ChannelVerdict uint8

const (
	// ChannelInDoubt means there is no usable result: none yet, one that this
	// server's processors make implausible, or a graphics card slower than real
	// time. It says nothing against the picture.
	ChannelInDoubt ChannelVerdict = iota
	ChannelFast
	ChannelSlow
)

// plausibleCoreSpeed is the least a working core contributes at 1080p, counting
// at most four. Old low-power cores measure above it; a far lower result means
// the check was disturbed or wrong.
const plausibleCoreSpeed = 0.2

// Judge reads the result for one height. speed is 0 when in doubt.
func (c ChannelCapability) Judge(codec string, height int) (verdict ChannelVerdict, speed float64) {
	t, ok := c.Tier(codec, height)
	if !ok {
		return ChannelInDoubt, 0
	}
	least := 1.0
	if t.Backend == "" || t.Backend == AccelNone {
		least = plausibleCoreSpeed * min(max(c.Cores, 1), 4) * (1080 * 1080) / float64(height*height)
	}
	switch {
	case t.Speed >= ChannelSpeedNeeded:
		return ChannelFast, t.Speed
	case t.Speed < least:
		return ChannelInDoubt, 0
	}
	return ChannelSlow, t.Speed
}

type channelCheck struct {
	result atomic.Pointer[ChannelCapability]
	start  sync.Once
	wake   chan struct{}
	runs   atomic.Int64 // completed or attempted checks
}

// ChannelCapability returns the stored check. It only reads: nothing that plays
// or opens a channel can start, queue or wait for a check. ok is false when
// there is no result yet, or the server now has less processor time than the
// check had.
func (m *Manager) ChannelCapability() (ChannelCapability, bool) {
	r := m.channelCheck.result.Load()
	if r == nil || hoststat.CPUAllowance().Cores < r.Cores*0.95 {
		return ChannelCapability{}, false
	}
	return *r, true
}

// StartChannelCheck measures, once per hardware and FFmpeg build, how fast this
// server runs the real channel pipeline, and keeps the answer in path. The
// server calls it at startup; RetestHardware repeats it. It works in the
// background, only while nothing is being encoded, and gives way at once.
func (m *Manager) StartChannelCheck(ctx context.Context, path string) {
	m.channelCheck.start.Do(func() {
		m.wg.Go(func() { m.channelCheckLoop(ctx, path) })
	})
}

func (m *Manager) retestChannels() {
	select {
	case m.channelCheck.wake <- struct{}{}:
	default:
	}
}

func (m *Manager) channelCheckLoop(ctx context.Context, path string) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		select {
		case <-m.stop:
			cancel()
		case <-ctx.Done():
		}
	}()
	retest, repeats := false, 0
	for {
		select {
		case <-m.hwReady:
		case <-ctx.Done():
			return
		}
		key := m.channelCheckKey(ctx)
		if ctx.Err() != nil {
			return
		}
		storedKey, stored, err := ReadCapabilityCache[ChannelCapability](path, channelCheckFormat)
		current := err == nil && storedKey == key && len(stored.Tiers) > 0 && stored.Cores <= hoststat.CPUAllowance().Cores*1.05
		if current && !retest {
			m.useChannelCapability(stored)
		} else {
			// Unverified or other hardware: the ordinary picture until measured.
			m.channelCheck.result.Store(nil)
			result, err := m.measureChannels(ctx)
			if ctx.Err() != nil {
				return
			}
			if err != nil {
				m.log.Info("channel check could not finish; channels keep their ordinary picture", "err", err)
			} else {
				m.useChannelCapability(result)
				if err := WriteCapabilityCache(path, channelCheckFormat, key, result); err != nil {
					m.log.Warn("channel check could not be stored", "err", err)
				}
				for _, t := range result.Tiers {
					m.log.Info("channel check", "height", t.Height, "codec", t.Codec, "backend", t.Backend, "speed", fmt.Sprintf("%.2fx", t.Speed), "cores", fmt.Sprintf("%.2f", t.Cores), "allowance", result.Cores)
				}
			}
		}
		var again <-chan time.Time
		if repeats < 5 && m.channelCheckInDoubt() {
			// Something disturbed the check. Try later rather than keep an answer
			// that cannot be right.
			repeats++
			again = time.After(time.Duration(repeats) * channelRecheckAfter)
		}
		retest = false
		select {
		case <-ctx.Done():
			return
		case <-again:
			retest = true
		case <-m.channelCheck.wake:
			retest, repeats = true, 0
		}
	}
}

// channelRecheckAfter spaces repeated checks after an implausible result.
const channelRecheckAfter = 10 * time.Minute

func (m *Manager) channelCheckInDoubt() bool {
	r := m.channelCheck.result.Load()
	if r == nil {
		return true
	}
	verdict, _ := r.Judge("h264", 1080)
	return verdict == ChannelInDoubt
}

func (m *Manager) useChannelCapability(c ChannelCapability) {
	m.channelCheck.result.Store(&c)
	m.channels.setMeasured(c)
}

// channelCheckKey identifies the hardware, driver and FFmpeg build together
// with this version of the measurement. It waits in the background while the
// hardware is being verified, and falls back to the FFmpeg build alone on
// systems where it cannot be.
func (m *Manager) channelCheckKey(ctx context.Context) string {
	for range 60 {
		if !m.opts.detectHW {
			break
		}
		if key := m.HardwareCapabilityKey(); key != "" {
			return fmt.Sprintf("%s/channel-%d", key, channelCheckVersion)
		}
		select {
		case <-ctx.Done():
			return ""
		case <-time.After(time.Second):
		}
	}
	return fmt.Sprintf("build:%s/channel-%d", capabilityBinaryHash(m.hardware().ffmpeg), channelCheckVersion)
}

// quietForCheck reports that no picture is being decoded or encoded, and that
// other programs leave the processor mostly free.
func (m *Manager) quietForCheck() bool {
	m.channels.mu.Lock()
	idle := len(m.channels.decoders) == 0 && len(m.channels.onDemand) == 0 && len(m.channels.grants) == 0
	m.channels.mu.Unlock()
	return idle && (m.opts.cpuLoad == nil || m.opts.cpuLoad() < 40)
}

func (m *Manager) measureChannels(ctx context.Context) (ChannelCapability, error) {
	for attempt := 0; ; attempt++ {
		run, finish := vaapiCalibration.waitIdleFor(ctx, false)
		if run == nil {
			return ChannelCapability{}, ctx.Err()
		}
		var result ChannelCapability
		err := errors.New("the server is busy")
		if m.quietForCheck() && m.hardwareChecksIdle() {
			m.channelCheck.runs.Add(1)
			result, err = m.measureChannelsOnce(run)
		}
		if undisturbed := finish(); err == nil && undisturbed {
			return result, nil
		} else if undisturbed && attempt >= 3 && m.quietForCheck() {
			return ChannelCapability{}, err
		}
		select {
		case <-ctx.Done():
			return ChannelCapability{}, ctx.Err()
		case <-time.After(30 * time.Second):
		}
	}
}

func (m *Manager) measureChannelsOnce(ctx context.Context) (ChannelCapability, error) {
	dir, err := os.MkdirTemp(m.tempDir, "channel-check-")
	if err != nil {
		return ChannelCapability{}, err
	}
	defer os.RemoveAll(dir)
	// Like an ordinary film: 24 fps, moving detail, light grain, about 10 Mbps.
	clip := filepath.Join(dir, "clip.mkv")
	generate := Command{Path: m.hardware().ffmpeg, Background: true, channelWork: true, Args: []string{"-v", "error", "-nostdin", "-y",
		"-f", "lavfi", "-i", "testsrc2=size=1920x1080:rate=24000/1001,scroll=h=0.002:v=0.001,noise=alls=3:allf=t+u",
		"-f", "lavfi", "-i", "sine=f=440:r=48000", "-t", "3", "-c:v", "libx264", "-preset", "veryfast", "-b:v", "10M", "-maxrate", "15M", "-bufsize", "20M", "-g", "48",
		"-pix_fmt", "yuv420p", "-c:a", "aac", "-ac", "2", clip}}
	clipCtx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	if err := m.runner.Run(clipCtx, generate); err != nil {
		return ChannelCapability{}, fmt.Errorf("test clip: %w", err)
	}
	result := ChannelCapability{Cores: hoststat.CPUAllowance().Cores}
	for _, height := range []int{720, 1080} {
		var tier ChannelTier
		for range 3 { // the best run is the least disturbed one
			run, err := m.measureChannelTier(ctx, clip, "h264", height)
			if err != nil {
				return ChannelCapability{}, fmt.Errorf("%dp: %w", height, err)
			}
			if run.Speed > tier.Speed {
				tier = run
			}
		}
		result.Tiers = append(result.Tiers, tier)
	}
	result.Sessions = m.measureEncoderSessions(ctx, result.Tiers[len(result.Tiers)-1].Backend)
	return result, nil
}

// measureChannelTier runs one channel as fast as it goes for about a second.
func (m *Manager) measureChannelTier(ctx context.Context, clip, codec string, height int) (ChannelTier, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	pixels := "yuv420p"
	if _, hardware := videoEncoder(codec, m.HWAccel(), features{}); hardware {
		pixels = "nv12"
	}
	f := RawFormat{Width: height * 16 / 9, Height: height, FPSNum: 30, FPSDen: 1, SampleRate: 48000, Channels: 2, PixelFormat: pixels}
	id := "channel-check-" + strconv.Itoa(height)
	dec, err := m.StartDecoder(ctx, DecoderRequest{SessionID: id, InputURL: clip, Format: f, Loop: true})
	if err != nil {
		return ChannelTier{}, err
	}
	defer dec.Close()
	// The check runs under the idle-analysis reservation, not a viewer slot.
	grant := &ChannelGrant{m: m, yield: make(chan struct{}), slot: &transcodeSlot{}}
	enc, err := m.StartEncoder(ctx, EncoderRequest{SessionID: id, Source: f, Grant: grant, SegmentDuration: 2 * time.Second,
		Decision: core.Decision{Kind: core.DecisionTranscode, VideoCodec: codec, AudioCodec: "aac", MaxHeight: height,
			BitrateKbps: map[int]int{720: 5000, 1080: 8000}[height], AudioChannels: 2, AudioSampleRate: 48000}})
	if err != nil {
		return ChannelTier{}, err
	}
	defer enc.Close()
	// Fill every queue first, so accepted pictures are encoded pictures.
	const warm, least, most = 60, 30, 600
	var from time.Time
	frames := 0
	for ; frames < warm+most; frames++ {
		if frames == warm {
			from = time.Now()
		}
		if frames >= warm+least && time.Since(from) >= time.Second {
			break
		}
		frame, err := dec.Next(ctx)
		if err != nil {
			return ChannelTier{}, err
		}
		if err := enc.Write(ctx, frame); err != nil {
			return ChannelTier{}, err
		}
	}
	speed := float64(frames-warm) / 30 / time.Since(from).Seconds()
	backend := AccelNone
	if source, ok := enc.(interface{ VideoBackend() string }); ok && source.VideoBackend() != "" {
		backend = source.VideoBackend()
	}
	encoder := enc.(*continuousEncoder).currentChild()
	processes := []*continuousProcess{dec.(*continuousDecoder).continuousProcess}
	if encoder != nil {
		processes = append(processes, encoder.proc)
	}
	enc.Close()
	dec.Close()
	used := time.Duration(0)
	for _, p := range processes {
		if p == nil {
			continue
		}
		<-p.done
		if source, ok := p.proc.(interface {
			CPUTime() (time.Duration, time.Duration)
		}); ok {
			user, system := source.CPUTime()
			used += user + system
		}
	}
	return ChannelTier{Codec: codec, Height: height, Backend: backend, Speed: speed, Cores: used.Seconds() / (float64(frames) / 30)}, nil
}

// leastChannelCores is the least a 1080p channel can plausibly use.
const leastChannelCores = 0.08

// setMeasured scales the ledger's model to this server: what one 1080p (or
// 720p) channel really used against what the model expected.
func (l *channelLedger) setMeasured(c ChannelCapability) {
	tiers := slices.Clone(c.Tiers)
	slices.SortFunc(tiers, func(a, b ChannelTier) int { return b.Height - a.Height })
	for _, t := range tiers {
		if verdict, _ := c.Judge(t.Codec, t.Height); t.Codec != "h264" || t.Cores <= 0 || verdict == ChannelInDoubt {
			continue
		}
		work := ChannelWork{Codec: t.Codec, Height: t.Height, WorkingHeight: t.Height}
		model := channelInputCores*channelScale(t.Height, 30, 1) + work.cores(t.Backend != AccelNone && t.Backend != "")
		l.mu.Lock()
		// The model is already pessimistic; a wrong result must not make it more
		// so. Nor can a channel that decodes and copies raw pictures be nearly
		// free: some systems lose part of a child process's time.
		l.factor = min(1, t.Cores/model)
		if t.Cores < leastChannelCores*channelScale(t.Height, 30, 1) {
			l.factor = unmeasuredCost
		}
		l.mu.Unlock()
		return
	}
}
