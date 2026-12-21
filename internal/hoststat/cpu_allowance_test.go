package hoststat

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func cpuFixture(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, body := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestReadCPUAllowance(t *testing.T) {
	const (
		v2Mount = "30 24 0:26 / /sys/fs/cgroup rw - cgroup2 cgroup rw\n"
		v1Mount = "31 24 0:27 / /sys/fs/cgroup/cpu,cpuacct rw - cgroup cgroup rw,cpu,cpuacct\n"
		sixteen = "Name:\tether\nCpus_allowed_list:\t0-15\n"
	)
	for _, tc := range []struct {
		name  string
		files map[string]string
		want  float64
		ok    bool
	}{
		{"no quota", map[string]string{"proc/self/status": sixteen}, 16, true},
		{"split affinity", map[string]string{"proc/self/status": "Cpus_allowed_list:\t0-2,8,10-11\n"}, 6, true},
		{"v2 fraction", map[string]string{
			"proc/self/status": sixteen, "proc/self/cgroup": "0::/app\n", "proc/self/mountinfo": v2Mount,
			"sys/fs/cgroup/app/cpu.max": "150000 100000\n"}, 1.5, true},
		{"v2 tighter parent", map[string]string{
			"proc/self/status": sixteen, "proc/self/cgroup": "0::/pod/app\n", "proc/self/mountinfo": v2Mount,
			"sys/fs/cgroup/pod/cpu.max": "200000 100000\n", "sys/fs/cgroup/pod/app/cpu.max": "max 100000\n"}, 2, true},
		{"v2 tighter child", map[string]string{
			"proc/self/status": sixteen, "proc/self/cgroup": "0::/pod/app\n", "proc/self/mountinfo": v2Mount,
			"sys/fs/cgroup/pod/cpu.max": "800000 100000\n", "sys/fs/cgroup/pod/app/cpu.max": "400000 100000\n"}, 4, true},
		{"v1 nested", map[string]string{
			"proc/self/status": sixteen, "proc/self/cgroup": "4:cpu,cpuacct:/docker/a\n", "proc/self/mountinfo": v1Mount,
			"sys/fs/cgroup/cpu,cpuacct/docker/cpu.cfs_quota_us": "300000\n", "sys/fs/cgroup/cpu,cpuacct/docker/cpu.cfs_period_us": "100000\n",
			"sys/fs/cgroup/cpu,cpuacct/docker/a/cpu.cfs_quota_us": "-1\n", "sys/fs/cgroup/cpu,cpuacct/docker/a/cpu.cfs_period_us": "100000\n"}, 3, true},
		{"hybrid uses the v1 quota", map[string]string{
			"proc/self/status": sixteen, "proc/self/cgroup": "4:cpu,cpuacct:/a\n0::/a\n", "proc/self/mountinfo": v2Mount + v1Mount,
			"sys/fs/cgroup/cpu,cpuacct/a/cpu.cfs_quota_us": "250000\n", "sys/fs/cgroup/cpu,cpuacct/a/cpu.cfs_period_us": "100000\n"}, 2.5, true},
		{"affinity below quota", map[string]string{
			"proc/self/status": "Cpus_allowed_list:\t3\n", "proc/self/cgroup": "0::/app\n", "proc/self/mountinfo": v2Mount,
			"sys/fs/cgroup/app/cpu.max": "400000 100000\n"}, 1, true},
		{"unreadable quota is partial", map[string]string{
			"proc/self/status": sixteen, "proc/self/cgroup": "0::/app\n", "proc/self/mountinfo": v2Mount,
			"sys/fs/cgroup/app/cpu.max": "garbage\n"}, 16, false},
		{"missing affinity uses the start count", map[string]string{"proc/self/cgroup": "0::/\n"}, 12, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := readCPUAllowance(cpuFixture(t, tc.files), "linux", 12)
			if got != tc.want || ok != tc.ok {
				t.Fatalf("allowance = %v, %v; want %v, %v", got, ok, tc.want, tc.ok)
			}
		})
	}
	if got, ok := readCPUAllowance("", "darwin", 12); got != 12 || !ok {
		t.Fatalf("other systems = %v, %v; want the CPU count", got, ok)
	}
}

func TestCPUAllowanceRefresh(t *testing.T) {
	now := time.Unix(0, 0)
	cores, ok, reads := 8.0, true, 0
	c := cpuAllowanceCache{now: func() time.Time { return now }, read: func() (float64, bool) { reads++; return cores, ok }}
	check := func(want float64, wantReads int) {
		t.Helper()
		if got := c.get(); got != want || reads != wantReads {
			t.Fatalf("allowance = %v after %d reads; want %v after %d", got, reads, want, wantReads)
		}
	}
	check(8, 1)
	cores = 2
	check(8, 1) // still fresh
	now = now.Add(cpuAllowanceTTL)
	check(2, 2) // a lowered quota applies
	cores, ok = 16, false
	now = now.Add(cpuAllowanceTTL)
	check(2, 3) // a partial reading keeps the last complete one
}
