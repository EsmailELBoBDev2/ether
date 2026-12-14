package transcode

import (
	"slices"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

const hardwareHealthCooldown = 5 * time.Minute

func (g *hardwareCapacity) coolingDown(hw core.HWAccel) bool {
	if g == nil || hw.Name == "" || hw.Name == AccelNone {
		return false
	}
	device, budget, _ := hardwareCommand(Command{
		hardwareBackend: hw.Name,
		hardwareDevice:  hw.Device,
	})
	if budget == 0 || device == "" {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	st := g.devices[device]
	return st != nil && time.Now().Before(st.until)
}

func (m *Manager) hardwareGateLocked() *hardwareCapacity {
	if m.hwGate != nil {
		return m.hwGate
	}
	if runner, ok := m.runner.(hardwareRunner); ok {
		return runner.gate
	}
	return nil
}

// OnChange registers an additional callback invoked (outside m.mu) whenever
// owner-visible transcoder capability or hardware encoder health changes.
func (m *Manager) OnChange(fn func()) {
	if m == nil || fn == nil {
		return
	}
	m.mu.Lock()
	m.onChangeHooks = append(m.onChangeHooks, fn)
	m.mu.Unlock()
}

func (m *Manager) notifyChange() {
	if m == nil {
		return
	}
	if m.opts.onChange != nil {
		m.opts.onChange()
	}
	m.mu.Lock()
	hooks := slices.Clone(m.onChangeHooks)
	m.mu.Unlock()
	for _, fn := range hooks {
		fn()
	}
}

// WorkingHardwareEncoder reports whether this manager currently has at least
// one detected, usable hardware video encoder that is not failed or cooling
// down. The verdict is based on detected working hardware regardless of whether
// hwAccel is set to "auto" or an explicit accelerator name.
func (m *Manager) WorkingHardwareEncoder() bool {
	if m == nil {
		return false
	}
	st := m.hardware()
	if st == nil || st.detectErr != "" {
		return false
	}
	now := m.now()
	m.mu.Lock()
	if m.closed || m.cfg.VideoEncodeBlocked() || m.cfg.VideoTranscodingOff() {
		m.mu.Unlock()
		return false
	}
	var candidates []core.HWAccel
	for _, dev := range st.devices() {
		if dev == nil || dev.hw.Name == "" || dev.hw.Name == AccelNone || len(dev.hw.Encoders) == 0 {
			continue
		}
		if until, failed := m.hwFailed[routeFor(dev.hw)]; failed && now.Before(until) {
			continue
		}
		candidates = append(candidates, dev.hw)
	}
	gate := m.hardwareGateLocked()
	m.mu.Unlock()
	for _, hw := range candidates {
		if gate != nil && gate.coolingDown(hw) {
			continue
		}
		return true
	}
	return false
}

func (m *Manager) syncHardwareHealth() bool {
	if m == nil {
		return false
	}
	next := m.WorkingHardwareEncoder()
	m.mu.Lock()
	changed := m.hwWorkingKnown && m.hwLastWorking != next
	m.hwLastWorking = next
	m.hwWorkingKnown = true
	m.mu.Unlock()
	return changed
}

func (m *Manager) recordHardwareFailure(hw core.HWAccel) bool {
	if m == nil || hw.Name == "" || hw.Name == AccelNone {
		return false
	}
	prev := m.WorkingHardwareEncoder()
	until := m.now().Add(hardwareHealthCooldown)
	m.mu.Lock()
	if m.hwFailed == nil {
		m.hwFailed = make(map[hardwareRoute]time.Time)
	}
	m.hwFailed[routeFor(hw)] = until
	m.mu.Unlock()
	next := m.WorkingHardwareEncoder()
	m.mu.Lock()
	changed := (prev != next) || (m.hwWorkingKnown && m.hwLastWorking != next)
	m.hwLastWorking = next
	m.hwWorkingKnown = true
	m.mu.Unlock()
	return changed
}

// RecordHardwareFailure marks hw unhealthy for the hardware health cooldown
// window and triggers onChange callbacks if WorkingHardwareEncoder() flipped.
func (m *Manager) RecordHardwareFailure(hw core.HWAccel) {
	if m.recordHardwareFailure(hw) {
		m.notifyChange()
	}
}

func (m *Manager) recordHardwareSuccess(hw core.HWAccel) bool {
	if m == nil || hw.Name == "" || hw.Name == AccelNone {
		return false
	}
	prev := m.WorkingHardwareEncoder()
	m.mu.Lock()
	delete(m.hwFailed, routeFor(hw))
	m.mu.Unlock()
	next := m.WorkingHardwareEncoder()
	m.mu.Lock()
	changed := (prev != next) || (m.hwWorkingKnown && m.hwLastWorking != next)
	m.hwLastWorking = next
	m.hwWorkingKnown = true
	m.mu.Unlock()
	return changed
}

// RecordHardwareSuccess clears any recorded failure for hw and triggers
// onChange callbacks if WorkingHardwareEncoder() recovered.
func (m *Manager) RecordHardwareSuccess(hw core.HWAccel) {
	if m.recordHardwareSuccess(hw) {
		m.notifyChange()
	}
}
