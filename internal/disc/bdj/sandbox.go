package bdj

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
)

type launcher struct {
	path string
	args []string
	env  []string
	dir  string
}

func sandbox(bundle, mode, local, temp string) (launcher, error) {
	switch runtime.GOOS {
	case "linux":
		bwrap, err := exec.LookPath("bwrap")
		if err != nil {
			return launcher{}, fmt.Errorf("BD-J requires Bubblewrap: %w", err)
		}
		args := []string{
			"--unshare-all", "--unshare-user", "--disable-userns", "--die-with-parent", "--new-session", "--cap-drop", "ALL",
			"--clearenv", "--proc", "/proc", "--dev", "/dev",
			"--size", "67108864", "--tmpfs", "/tmp", "--chdir", "/tmp",
			"--ro-bind", "/usr/lib", "/usr/lib", "--ro-bind-try", "/usr/lib64", "/usr/lib64",
			"--ro-bind-try", "/lib", "/lib", "--ro-bind-try", "/lib64", "/lib64",
			"--ro-bind-try", "/etc/ld.so.cache", "/etc/ld.so.cache",
			"--ro-bind-try", "/etc/fonts", "/etc/fonts",
			"--ro-bind-try", "/usr/share/fontconfig", "/usr/share/fontconfig",
			"--ro-bind-try", "/usr/share/fonts", "/usr/share/fonts",
			"--ro-bind", bundle, "/runtime",
		}
		for key, value := range environment("/runtime", "/tmp") {
			args = append(args, "--setenv", key, value)
		}
		if local != "" {
			destination := "/disc"
			if filepath.Base(local) == "BDMV" {
				args = append(args, "--dir", destination)
				destination += "/BDMV"
			}
			args = append(args, "--ro-bind", local, destination)
			local = "/disc"
		}
		return launcher{path: bwrap, args: append(args, "--", "/runtime/ether-bdj-sidecar", mode, local)}, nil
	case "darwin":
		const sandboxExec = "/usr/bin/sandbox-exec"
		if _, err := os.Stat(sandboxExec); err != nil {
			return launcher{}, fmt.Errorf("BD-J requires sandbox-exec: %w", err)
		}
		host := filepath.Join(bundle, "ether-bdj-sidecar")
		profile := `(version 1)
(deny default)
(allow process-exec (literal ` + strconv.Quote(host) + `))
(allow sysctl-read)
(allow mach-lookup (global-name "com.apple.system.logger"))
(allow file-read-data file-read-metadata (literal "/"))
(allow file-read* (subpath "/System/Library") (subpath "/usr/lib") (subpath "/private/var/db/dyld")
  (literal "/dev/null") (literal "/dev/random") (literal "/dev/urandom")
  (subpath ` + strconv.Quote(bundle) + `)
  (subpath ` + strconv.Quote(temp) + `))
(allow file-write* (subpath ` + strconv.Quote(temp) + `) (literal "/dev/null"))
(allow file-map-executable (subpath ` + strconv.Quote(bundle) + `) (subpath "/System/Library") (subpath "/usr/lib"))
`
		parents := make(map[string]bool)
		for _, path := range []string{bundle, temp, local} {
			if path == "" {
				continue
			}
			for path = filepath.Dir(path); path != "/" && !parents[path]; path = filepath.Dir(path) {
				parents[path] = true
				profile += "(allow file-read-metadata (literal " + strconv.Quote(path) + "))\n"
			}
		}
		if local != "" {
			profile += "(allow file-read* (subpath " + strconv.Quote(local) + "))\n"
			if filepath.Base(local) == "BDMV" {
				local = filepath.Dir(local)
				profile += "(allow file-read-metadata (literal " + strconv.Quote(local) + "))\n"
			}
		}
		env := make([]string, 0, 9)
		for key, value := range environment(bundle, temp) {
			env = append(env, key+"="+value)
		}
		return launcher{path: sandboxExec, args: []string{"-p", profile, host, mode, local}, env: env, dir: temp}, nil
	default:
		return launcher{}, errors.New("BD-J sandbox unavailable on this OS")
	}
}

func environment(bundle, temp string) map[string]string {
	return map[string]string{
		"ETHER_BDJ_FONTS":           filepath.Join(bundle, "fonts"),
		"JAVA_HOME":                 filepath.Join(bundle, "jre"),
		"LIBBLURAY_CP":              filepath.Join(bundle, "jars", "libbluray-j2se-1.3.4.jar"),
		"HOME":                      temp,
		"TMPDIR":                    temp,
		"XDG_CACHE_HOME":            temp,
		"XDG_DATA_HOME":             temp,
		"LIBBLURAY_CACHE_ROOT":      filepath.Join(temp, "buda") + "/",
		"LIBBLURAY_PERSISTENT_ROOT": filepath.Join(temp, "persistent") + "/",
		"LC_ALL":                    "C.UTF-8",
	}
}
