package transcode

import (
	"context"
	"errors"
	"sync"
	"time"
)

// ErrNoChannelCapacity refuses optional channel work. It is never returned for
// ChannelWorkBaseline.
var ErrNoChannelCapacity = errors.New("transcode: no spare capacity for an optional channel picture")

// ChannelWorkKind says whether work must run or may be given up.
type ChannelWorkKind uint8

const (
	// ChannelWorkBaseline is what a channel always gets. It is always granted
	// and counted; the encoder limit still applies when the encoder starts.
	ChannelWorkBaseline ChannelWorkKind = iota
	// ChannelWorkOptional improves on the baseline. It is granted only when it
	// fits, and is asked to yield when other work needs the room.
	ChannelWorkOptional
)

// ChannelWork describes one rendition encoder.
type ChannelWork struct {
	Kind          ChannelWorkKind
	Codec         string // "h264" or "hevc"
	Height        int
	WorkingHeight int // picture received from the channel's clock
	FPSNum        int
	FPSDen        int
}

// ChannelGrant is one rendition encoder's reservation. Pass it in
// EncoderRequest.Grant: the encoder's slot then belongs to the grant, so it
// survives an exchange of encoders, and the grant is re-priced if the encoder
// falls back to the processor.
type ChannelGrant struct {
	m *Manager

	// Guarded by the ledger.
	work     ChannelWork
	hardware bool
	cores    float64
	yielding bool
	yield    chan struct{}
	released bool

	// Guarded by the manager.
	slot     *transcodeSlot
	slotDone func() // releases slot and what was taken with it
	extra    bool
	shared   int // encoders using slot when several may; see ShareSlot
	share    bool
}

// ShareSlot lets every encoder started under this grant count as one against the
// encoder limit. It is for a better picture and the ordinary one it replaces:
// both serve viewers who would share a single encoder without the better one.
// The slot is free whenever none of them runs. Call it before the first encoder.
func (g *ChannelGrant) ShareSlot() {
	if g.m == nil {
		return
	}
	g.m.mu.Lock()
	g.share = true
	g.m.mu.Unlock()
}

// Yielded is closed when optional work must be given up. The holder either
// calls Replace with baseline work or stops its encoder and calls Release. Read
// it again after every Replace.
func (g *ChannelGrant) Yielded() <-chan struct{} {
	l := g.m.channels
	l.mu.Lock()
	defer l.mu.Unlock()
	return g.yield
}

func (g *ChannelGrant) yieldLocked() {
	if !g.yielding {
		g.yielding = true
		close(g.yield)
	}
}

// SetExtra marks an encoder whose viewers another running rendition could take
// over. Only such an encoder gives its slot to playback; every other one stands
// in for a baseline rendition that would hold a slot anyway.
func (g *ChannelGrant) SetExtra(extra bool) {
	g.m.mu.Lock()
	g.extra = extra
	g.m.mu.Unlock()
}

// Release returns the reservation. Call it once the encoder has exited; later
// calls do nothing.
func (g *ChannelGrant) Release() {
	if g == nil || g.m == nil {
		return
	}
	l := g.m.channels
	l.mu.Lock()
	done := g.released
	g.released = true
	delete(l.grants, g)
	l.mu.Unlock()
	if done {
		return
	}
	g.m.mu.Lock()
	release := g.slotDone
	g.slotDone = nil
	g.m.mu.Unlock()
	if release != nil {
		release()
	}
}

// Replace re-prices the grant for another rendition while its slot stays
// taken, so a full host can exchange one encoder for another. The old encoder
// must have exited. Baseline work always succeeds. Optional work never waits
// and never displaces anything; when refused, the previous reservation stands.
func (g *ChannelGrant) Replace(work ChannelWork) error {
	l := g.m.channels
	hardware := g.m.channelEncoderHardware(work.Codec)
	l.mu.Lock()
	defer l.mu.Unlock()
	if g.released {
		return errors.New("transcode: the channel reservation was released")
	}
	cores := work.cores(hardware)
	if work.Kind == ChannelWorkOptional {
		if !l.optionalFitsLocked(work, cores-g.cores, hardware) {
			return ErrNoChannelCapacity
		}
	}
	g.work, g.hardware, g.cores = work, hardware, cores
	if g.yielding {
		g.yielding, g.yield = false, make(chan struct{})
	}
	l.relieveLocked()
	return nil
}

// setRoute re-prices a grant whose encoder now runs on another route.
func (g *ChannelGrant) setRoute(hardware bool) {
	if g == nil {
		return
	}
	l := g.m.channels
	l.mu.Lock()
	defer l.mu.Unlock()
	if g.released || g.hardware == hardware {
		return
	}
	g.hardware, g.cores = hardware, g.work.cores(hardware)
	l.relieveLocked()
}

func (m *Manager) channelEncoderHardware(codec string) bool {
	_, hardware := videoEncoder(codec, m.HWAccel(), features{})
	return hardware
}

// ReserveChannelWork reserves one rendition encoder without waiting. The
// encoder limit is applied when the encoder starts.
func (m *Manager) ReserveChannelWork(work ChannelWork) (*ChannelGrant, error) {
	hardware := m.channelEncoderHardware(work.Codec)
	g := &ChannelGrant{m: m, work: work, hardware: hardware, cores: work.cores(hardware), yield: make(chan struct{})}
	l := m.channels
	l.mu.Lock()
	defer l.mu.Unlock()
	if work.Kind == ChannelWorkOptional && !l.optionalFitsLocked(work, g.cores, hardware) {
		return nil, ErrNoChannelCapacity
	}
	l.grants[g] = struct{}{}
	l.relieveLocked()
	if work.Kind == ChannelWorkOptional {
		m.channelWatch.Do(func() { go m.watchChannelGrants() })
	}
	return g, nil
}

// watchChannelGrants re-checks optional grants against limits that change by
// themselves: the processor allowance and prepared inputs coming on air.
func (m *Manager) watchChannelGrants() {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-m.stop:
			return
		case <-t.C:
			m.channels.relieve()
		}
	}
}

// yieldChannelSlotLocked gives playback the slot of an optional encoder whose
// viewers can move to a rendition that is already running. The slot changes
// hands at once; the encoder stops at its next segment.
func (m *Manager) yieldChannelSlotLocked() bool {
	l := m.channels
	if l == nil {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	for g := range l.grants {
		if g.work.Kind == ChannelWorkOptional && g.extra && g.slot != nil && !g.slot.released {
			g.yieldLocked()
			m.releaseSlotLocked(g.slot)
			return true
		}
	}
	return false
}

// acquireChannelSlot takes an encoder's viewer slot, or keeps the one its grant
// already holds. A grant's slot is returned by Release, not by the encoder.
func (m *Manager) acquireChannelSlot(ctx context.Context, r EncoderRequest) (context.Context, *transcodeSlot, func(), error) {
	g := r.Grant
	if g != nil {
		m.mu.Lock()
		slot := g.slot
		held := slot != nil && !slot.released
		share := g.share
		if held && share {
			g.shared++
		}
		m.mu.Unlock()
		if held {
			if share {
				return ctx, slot, sync.OnceFunc(g.leaveSlot), nil
			}
			return ctx, slot, func() {}, nil
		}
	}
	ctx, slot, release, err := m.acquirePrioritySlotForGroup(ctx, SlotViewer, false, r.ClientCaps.MultiviewGroup)
	if err != nil || g == nil {
		return ctx, slot, release, err
	}
	m.mu.Lock()
	// A slot that playback took still owes what was acquired with it.
	previous := g.slotDone
	g.slot, g.slotDone = slot, release
	share := g.share
	if share {
		g.shared = 1
	}
	m.mu.Unlock()
	if previous != nil {
		previous()
	}
	if share {
		return ctx, slot, sync.OnceFunc(g.leaveSlot), nil
	}
	return ctx, slot, func() {}, nil
}

// leaveSlot ends one encoder's use of a shared slot.
func (g *ChannelGrant) leaveSlot() {
	g.m.mu.Lock()
	g.shared--
	var release func()
	if g.shared == 0 {
		release, g.slot, g.slotDone = g.slotDone, nil, nil
	}
	g.m.mu.Unlock()
	if release != nil {
		release()
	}
}
