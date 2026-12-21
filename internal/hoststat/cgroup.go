package hoststat

import (
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

var mountPathUnescaper = strings.NewReplacer(
	`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`,
)

// memoryGroups walks the process's memory hierarchy up to each visible mount root.
func memoryGroups(root string) []cacheMemoryGroup {
	return controllerGroups(root, "memory",
		cacheMemoryGroup{limit: "memory.max", current: "memory.current"},
		cacheMemoryGroup{limit: "memory.limit_in_bytes", current: "memory.usage_in_bytes"})
}

// controllerGroups lists the process's cgroups for one controller, from its
// own group up to each visible mount root, on v2, v1 and hybrid hosts. The
// mount root can itself be a delegated cgroup under Docker or systemd. Only
// directories holding the template's limit file are returned.
func controllerGroups(root, controller string, v2, v1 cacheMemoryGroup) []cacheMemoryGroup {
	if root == "" {
		if runtime.GOOS != "linux" {
			return nil
		}
		root = "/"
	}
	var v2Path, v1Path string
	b, _ := os.ReadFile(filepath.Join(root, "proc/self/cgroup"))
	for line := range strings.SplitSeq(string(b), "\n") {
		fields := strings.SplitN(line, ":", 3)
		if len(fields) != 3 {
			continue
		}
		switch {
		case fields[0] == "0" && fields[1] == "":
			v2Path = fields[2]
		case slices.Contains(strings.Split(fields[1], ","), controller):
			v1Path = fields[2]
		}
	}

	groups := make([]cacheMemoryGroup, 0, 4)
	add := func(group cacheMemoryGroup, mount, mountRoot, member string) {
		// Paths reported by procfs follow Linux rules even when read from a
		// fixture on another OS. Convert to native paths only for file access.
		mount = path.Clean("/" + mount)
		mountRoot = path.Clean("/" + mountRoot)
		memberPath := path.Clean("/" + member)
		prefix := strings.TrimSuffix(mountRoot, "/") + "/"
		relative, underRoot := strings.CutPrefix(memberPath, prefix)
		if memberPath == mountRoot || member == "/" {
			// A private cgroup namespace can report "/" for a mount
			// whose root is shown with its host-side path.
			relative = ""
		} else if !underRoot {
			return
		}
		for dir := path.Join(mount, relative); ; dir = path.Dir(dir) {
			nativeDir, err := filepath.Localize(strings.TrimPrefix(dir, "/"))
			if dir == "/" {
				nativeDir, err = ".", nil
			}
			if err == nil {
				entry := group
				entry.dir = filepath.Join(root, nativeDir)
				if _, err := os.Stat(filepath.Join(entry.dir, group.limit)); err == nil && !slices.Contains(groups, entry) {
					groups = append(groups, entry)
				}
			}
			if dir == mount {
				break
			}
		}
	}
	info, _ := os.ReadFile(filepath.Join(root, "proc/self/mountinfo"))
	var v2Mounted, v1Mounted bool
	for line := range strings.SplitSeq(string(info), "\n") {
		before, after, ok := strings.Cut(line, " - ")
		fields, fs := strings.Fields(before), strings.Fields(after)
		if !ok || len(fields) < 5 || len(fs) < 3 {
			continue
		}
		mountRoot := mountPathUnescaper.Replace(fields[3])
		mount := mountPathUnescaper.Replace(fields[4])
		switch {
		case fs[0] == "cgroup2" && v2Path != "":
			add(v2, mount, mountRoot, v2Path)
			v2Mounted = true
		case fs[0] == "cgroup" && v1Path != "" && slices.Contains(strings.Split(fs[2], ","), controller):
			add(v1, mount, mountRoot, v1Path)
			v1Mounted = true
		}
	}
	// Conventional mounts also work when procfs is unavailable.
	if !v2Mounted && (len(b) == 0 || v2Path != "") {
		add(v2, "/sys/fs/cgroup", "/", v2Path)
	}
	if !v1Mounted && (len(b) == 0 || v1Path != "") {
		add(v1, "/sys/fs/cgroup/"+controller, "/", v1Path)
	}
	return groups
}
