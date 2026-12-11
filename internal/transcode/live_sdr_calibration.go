package transcode

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/braedonsaunders/ether/internal/store"
)

func init() {
	store.Register("transcode", 3, `CREATE TABLE transcode_live_sdr (
 identity TEXT PRIMARY KEY, factor DOUBLE PRECISION NOT NULL, hardware_scale INTEGER NOT NULL);`)
}

var liveSDRKey = vaapiSpeedKey{
	vaapiToneKey: vaapiToneKey{source: rangeHDR10, encoder: "h264_vaapi"},
	input:        2160, output: 1080, fps: 50,
}

// PrepareLiveSDR follows the lifetime of a configured Live TV lineup.
// Playback admission only reads the in-memory result.
func (m *Manager) PrepareLiveSDR(ctx context.Context) {
	m.mu.Lock()
	m.liveSDRCtx = ctx
	m.mu.Unlock()
	m.prepareLiveSDR(m.hardware(), ctx)
}

func (m *Manager) prepareLiveSDR(st *hardwareState, ctx context.Context) {
	if ctx == nil || ctx.Err() != nil || m.opts.decodeDB == nil || m.videoEncodeBlocked() ||
		st.hw.Name != AccelVAAPI || st.vaapiSpeed == nil || st.hw.NoGPUScale ||
		!st.feat.hasFilter("tonemapx") || !st.feat.hasFilter("scale_vaapi") ||
		!slices.Contains(st.hw.Encoders, liveSDRKey.encoder) {
		return
	}
	c := st.vaapiSpeed
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ctx.Err() != nil || c.liveSDR != nil && c.liveSDRScope.Err() == nil {
		return
	}
	entry := &vaapiSpeedEntry{done: make(chan struct{})}
	c.liveSDR, c.liveSDRScope = entry, ctx
	c.wg.Go(func() {
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		stop := context.AfterFunc(c.ctx, cancel)
		defer stop()
		identity := m.liveSDRIdentity(ctx, st)
		var result vaapiSpeedResult
		var known bool
		if identity != "" {
			result, known = c.prepareLiveSDRForIdentity(ctx, identity)
		}
		c.mu.Lock()
		entry.result = result
		if c.liveSDR == entry && !known {
			c.liveSDR = nil
		}
		close(entry.done)
		c.mu.Unlock()
	})
}

func (m *Manager) liveSDRIdentity(ctx context.Context, st *hardwareState) string {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	device := vaapiDevice(st.hw)
	gpu, err := filepath.EvalSymlinks(filepath.Join(sysfsDRM, filepath.Base(device), "device"))
	kernel, kernelErr := os.ReadFile("/proc/sys/kernel/osrelease")
	if err != nil || kernelErr != nil {
		return ""
	}
	driver := capabilityVAAPIDriver(ctx, m.runner, st.ffmpeg, device)
	build := capabilityBinaryHash(st.ffmpeg)
	if driver == "" || build == "" {
		return ""
	}
	host, _ := os.Hostname()
	parts := []string{"uhd50-hdr10-h264-1080p-v1", m.opts.capabilityNode, host, gpu,
		qsvDeviceDriverFingerprint(device), driver, strings.TrimSpace(string(kernel)), st.version, build}
	data, _ := json.Marshal(parts)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func (c *vaapiSpeedCache) prepareLiveSDRForIdentity(ctx context.Context, identity string) (vaapiSpeedResult, bool) {
	m := c.m
	load := func(ctx context.Context) (vaapiSpeedResult, error) {
		ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		result := vaapiSpeedResult{revision: c.state().toneCapabilityRevision()}
		var scale int
		err := m.opts.decodeDB.QueryRowContext(ctx, `SELECT factor, hardware_scale FROM transcode_live_sdr WHERE identity=?`, identity).
			Scan(&result.cpu, &scale)
		result.cpuScale = scale != 0
		return result, err
	}
	for ctx.Err() == nil {
		result, err := load(ctx)
		switch {
		case err == nil:
			m.log.Info("Loaded 1080p SDR broadcast calibration", "cpuFactor", result.cpu)
			return result, true
		case !errors.Is(err, sql.ErrNoRows):
			m.log.Warn("Read 1080p SDR broadcast calibration", "err", err)
			return vaapiSpeedResult{}, false
		}
		idle, finish := vaapiCalibration.waitIdle(ctx)
		if finish == nil {
			break
		}
		result, err = load(idle)
		if errors.Is(err, sql.ErrNoRows) {
			probe, cancel := context.WithTimeout(idle, 16*time.Second)
			result, err = c.benchmarkRoutes(probe, liveSDRKey, "", c.state().toneCapabilityRevision(), true)
			cancel()
			if err != nil {
				result.cpu, result.cpuScale = 0, false
			}
			if idle.Err() == nil {
				scale := 0
				if result.cpuScale {
					scale = 1
				}
				write, stop := context.WithTimeout(idle, 2*time.Second)
				_, err = m.opts.decodeDB.ExecContext(write, `INSERT INTO transcode_live_sdr(identity, factor, hardware_scale) VALUES(?,?,?) ON CONFLICT(identity) DO NOTHING`,
					identity, result.cpu, scale)
				stop()
			}
		}
		if !finish() {
			continue // A viewer preempted the probe. Retry on the next idle interval.
		}
		if err != nil {
			m.log.Warn("Store 1080p SDR broadcast calibration", "err", err)
			return vaapiSpeedResult{}, false
		}
		m.log.Info("Measured 1080p SDR broadcast calibration", "cpuFactor", result.cpu)
		return result, true
	}
	return vaapiSpeedResult{}, false
}
