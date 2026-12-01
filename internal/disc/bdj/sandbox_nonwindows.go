//go:build !windows

package bdj

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"time"
)

type launcher struct {
	path string
	args []string
	env  []string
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
		return launcher{bwrap, append(args, "--", "/runtime/ether-bdj-sidecar", mode, local), nil}, nil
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
(allow file-read* (subpath "/System/Library") (subpath "/usr/lib") (subpath "/private/var/db/dyld")
  (literal "/dev/null") (literal "/dev/random") (literal "/dev/urandom")
  (subpath ` + strconv.Quote(bundle) + `)
  (subpath ` + strconv.Quote(temp) + `))
(allow file-write* (subpath ` + strconv.Quote(temp) + `) (literal "/dev/null"))
(allow file-map-executable (subpath ` + strconv.Quote(bundle) + `) (subpath "/System/Library") (subpath "/usr/lib"))
`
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
		return launcher{sandboxExec, []string{"-p", profile, host, mode, local}, env}, nil
	default:
		return launcher{}, errors.New("BD-J sandbox unavailable on this OS")
	}
}

func (run launcher) start(ctx context.Context, stderr io.Writer) (*os.File, *os.File, func() error, error) {
	cmd := exec.CommandContext(ctx, run.path, run.args...)
	cmd.Env = append([]string{}, run.env...)
	cmd.Stderr = stderr
	cmd.WaitDelay = time.Second
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, nil, nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, nil, nil, err
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return nil, nil, nil, err
	}
	return stdin.(*os.File), stdout.(*os.File), cmd.Wait, nil
}

func sandboxReady(bundle string) error {
	for _, member := range []string{
		"ether-bdj-sidecar", "jre/bin/java", "jars/libbluray-j2se-1.3.4.jar",
	} {
		info, err := os.Stat(filepath.Join(bundle, member))
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() || info.Size() == 0 {
			return fmt.Errorf("invalid BD-J bundle member %s", member)
		}
	}
	_, err := sandbox(bundle, "vfs", "", "")
	return err
}
