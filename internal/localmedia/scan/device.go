package scan

import (
	"fmt"
	"os"
	"sync"
)

// DeviceClass bounds how much concurrent I/O a device tolerates.
type DeviceClass uint8

const (
	ClassUnknown DeviceClass = iota
	ClassRotational
	ClassSSD
	ClassNetwork
)

// Limit returns the concurrent stat/readdir budget for the class:
// spinning disk ~2, SSD ~8, network ~4, unknown 2.
func (c DeviceClass) Limit() int {
	switch c {
	case ClassSSD:
		return 8
	case ClassNetwork:
		return 4
	default:
		return 2
	}
}

// deviceID identifies the device holding path, from its FileKey volume.
// A recorded ID that differs later means the share dropped.
func deviceID(path string, info os.FileInfo) string {
	k := fileKeyOf(path, info)
	if k.Volume == 0 {
		return ""
	}
	return fmt.Sprintf("vol:%d", k.Volume)
}

// deviceLimiter bounds concurrent I/O per physical device. The walk is
// sequential today, so it never blocks; it is the budget wave-2 parallel
// stat workers must take from.
type deviceLimiter struct {
	mu   sync.Mutex
	sems map[string]chan struct{}
}

func (s *Scanner) acquire(device string, class DeviceClass) func() {
	if s.limiter == nil {
		s.limiter = &deviceLimiter{sems: make(map[string]chan struct{})}
	}
	l := s.limiter
	l.mu.Lock()
	sem, ok := l.sems[device]
	if !ok {
		sem = make(chan struct{}, class.Limit())
		l.sems[device] = sem
	}
	l.mu.Unlock()
	sem <- struct{}{}
	return func() { <-sem }
}

// LimitFor reports the I/O budget for a root's device.
func (s *Scanner) LimitFor(rootID string) int {
	r, ok := s.root(rootID)
	if !ok {
		return ClassUnknown.Limit()
	}
	st, online := s.rootOnline(r, RootRecord{}, false)
	if !online {
		return ClassUnknown.Limit()
	}
	if st.Network {
		return ClassNetwork.Limit()
	}
	return deviceClassFor(r.Path).Limit()
}
