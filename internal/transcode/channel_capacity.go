package transcode

import (
	"errors"
	"sync"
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

// ChannelGrant is one reservation of processor time, an encoder slot, device
// capacity and raw picture memory. Pass it in EncoderRequest.Grant: the encoder
// then takes no second slot, and re-prices the grant if it falls back to the
// processor.
type ChannelGrant struct {
	yield     chan struct{}
	yieldOnce sync.Once
	release   func()
	replace   func(ChannelWork) error
}

// Yielded is closed when an optional grant must be given up. The holder stops
// its encoder and calls Release.
func (g *ChannelGrant) Yielded() <-chan struct{} { return g.yield }

// Release returns the reservation. Call it once the encoder has exited; later
// calls do nothing.
func (g *ChannelGrant) Release() {
	if g != nil && g.release != nil {
		g.release()
	}
}

// Replace re-prices the grant for another rendition without giving up its slot
// in between, so a full host can exchange one encoder for another. The old
// encoder must have exited. Replacing with baseline work never fails.
func (g *ChannelGrant) Replace(work ChannelWork) error { return g.replace(work) }

// ReserveChannelWork reserves one rendition encoder without waiting.
//
// Optional work is refused until capacity accounting is in place.
func (m *Manager) ReserveChannelWork(work ChannelWork) (*ChannelGrant, error) {
	accept := func(work ChannelWork) error {
		if work.Kind == ChannelWorkOptional {
			return ErrNoChannelCapacity
		}
		return nil
	}
	if err := accept(work); err != nil {
		return nil, err
	}
	return &ChannelGrant{yield: make(chan struct{}), release: func() {}, replace: accept}, nil
}
