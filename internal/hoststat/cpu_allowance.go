package hoststat

import (
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

// cpuAllowanceTTL bounds how long a changed quota or affinity goes unnoticed.
const cpuAllowanceTTL = 30 * time.Second

var cpuAllowance = cpuAllowanceCache{
	now:  time.Now,
	read: func() (float64, bool) { return readCPUAllowance("", runtime.GOOS, runtime.NumCPU()) },
}

// CPUAllowance reports how many CPU cores this process may use: its affinity,
// lowered by the tightest cgroup quota above it. Fractions are kept, unlike
// GOMAXPROCS, which rounds a quota up and never goes below two. Both limits can
// change while the server runs, so the value is read again every 30 seconds.
// A quota on a parent hidden by a private cgroup namespace cannot be seen.
func CPUAllowance() float64 { return cpuAllowance.get() }

type cpuAllowanceCache struct {
	mu    sync.Mutex
	now   func() time.Time
	read  func() (cores float64, ok bool)
	cores float64
	known bool // cores came from a complete reading
	at    time.Time
}

func (c *cpuAllowanceCache) get() float64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	if c.cores > 0 && now.Sub(c.at) < cpuAllowanceTTL {
		return c.cores
	}
	cores, ok := c.read()
	c.at = now
	// A partial reading never replaces a complete one.
	if ok || !c.known {
		c.cores, c.known = cores, ok
	}
	return c.cores
}

// readCPUAllowance reads the limits below root ("" is the host's own root).
// ok is false when a limit exists but could not be read; cores is then the
// best value the remaining limits give.
func readCPUAllowance(root, goos string, numCPU int) (cores float64, ok bool) {
	cores, ok = float64(max(1, numCPU)), true
	if goos != "linux" {
		return cores, true
	}
	if root == "" {
		root = "/"
	}
	// NumCPU is fixed when the process starts; the kernel's list is current.
	if n := allowedCPUs(filepath.Join(root, "proc/self/status")); n > 0 {
		cores = float64(n)
	} else {
		ok = false
	}
	groups := controllerGroups(root, "cpu",
		cacheMemoryGroup{limit: "cpu.max"}, cacheMemoryGroup{limit: "cpu.cfs_quota_us", current: "cpu.cfs_period_us"})
	for _, group := range groups {
		quota, limited, read := groupCPUQuota(group)
		if !read {
			ok = false
		} else if limited {
			cores = min(cores, quota)
		}
	}
	return cores, ok
}

// groupCPUQuota reads one cgroup's quota in cores. limited is false for an
// explicitly unlimited group.
func groupCPUQuota(group cacheMemoryGroup) (cores float64, limited, ok bool) {
	b, err := os.ReadFile(filepath.Join(group.dir, group.limit))
	if err != nil {
		return 0, false, false
	}
	fields := strings.Fields(string(b))
	if group.current != "" { // v1 keeps the period in its own file
		if len(fields) == 1 && fields[0] == "-1" {
			return 0, false, true
		}
		b, err := os.ReadFile(filepath.Join(group.dir, group.current))
		if err != nil {
			return 0, false, false
		}
		fields = append(fields, strings.Fields(string(b))...)
	}
	if len(fields) != 2 {
		return 0, false, false
	}
	if fields[0] == "max" {
		return 0, false, true
	}
	quota, quotaErr := strconv.ParseUint(fields[0], 10, 64)
	period, periodErr := strconv.ParseUint(fields[1], 10, 64)
	if quotaErr != nil || periodErr != nil || quota == 0 || period == 0 {
		return 0, false, false
	}
	return float64(quota) / float64(period), true, true
}

// allowedCPUs counts the CPUs in a proc status file's Cpus_allowed_list, or 0
// when it is absent or malformed.
func allowedCPUs(path string) int {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	for line := range strings.SplitSeq(string(b), "\n") {
		list, found := strings.CutPrefix(line, "Cpus_allowed_list:")
		if !found {
			continue
		}
		count := 0
		for part := range strings.SplitSeq(strings.TrimSpace(list), ",") {
			first, last, ranged := strings.Cut(part, "-")
			if !ranged {
				last = first
			}
			from, fromErr := strconv.Atoi(first)
			to, toErr := strconv.Atoi(last)
			if fromErr != nil || toErr != nil || from < 0 || to < from {
				return 0
			}
			count += to - from + 1
		}
		return count
	}
	return 0
}
