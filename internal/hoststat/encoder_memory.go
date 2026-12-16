package hoststat

import (
	"runtime/debug"
	"sync"
)

const (
	smallHostMemoryBudget = 2 << 30
	softwareEncoderMemory = 450 << 20
)

var effectiveMemoryBudget = sync.OnceValue(func() uint64 {
	return ResolveMemoryCapacity("", PhysicalMemory()).Effective()
})

// SmallMemoryHost reports whether the effective RAM or cgroup budget is known
// and at most 2 GiB.
func SmallMemoryHost() bool {
	budget := effectiveMemoryBudget()
	return budget > 0 && budget <= smallHostMemoryBudget
}

var encoderMemory struct {
	sync.Mutex
	active        bool
	previousLimit int64
}

// ReserveSoftwareEncoderMemory reserves memory for one software encoder on a
// small host. Release only once the encoder has exited.
func ReserveSoftwareEncoderMemory() (release func(), admitted bool) {
	if !SmallMemoryHost() {
		return nil, true
	}
	encoderMemory.Lock()
	defer encoderMemory.Unlock()
	if encoderMemory.active {
		return nil, false
	}
	encoderMemory.active = true
	encoderMemory.previousLimit = debug.SetMemoryLimit(-1)
	base := min(encoderMemory.previousLimit, containerMemoryLimit(effectiveMemoryBudget()))
	// Keep a usable target on hosts or explicit limits smaller than two reserves.
	debug.SetMemoryLimit(base - min(base/2, softwareEncoderMemory))
	return releaseSoftwareEncoderMemory, true
}

func releaseSoftwareEncoderMemory() {
	encoderMemory.Lock()
	defer encoderMemory.Unlock()
	debug.SetMemoryLimit(encoderMemory.previousLimit)
	encoderMemory.active = false
}
