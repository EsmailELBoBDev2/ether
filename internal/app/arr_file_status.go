package app

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"

	"github.com/braedonsaunders/ether/internal/config"
)

const maxArrCheckedFiles = 256

type arrFileStatus struct {
	Reachable     int    `json:"reachable"`
	Unreachable   int    `json:"unreachable"`
	ExamplePath   string `json:"examplePath,omitempty"`
	SymlinkTarget bool   `json:"symlinkTarget,omitempty"`
}

type arrCheckedFile struct {
	failed   unreachableArrFile
	sequence uint64
}

type arrCheckedConnection struct {
	mapping  string
	files    map[string]arrCheckedFile
	sequence uint64
}

type arrFileChecks struct {
	mu          sync.Mutex
	connections map[string]*arrCheckedConnection
	opener      func(config.ArrIntegration, string) (*os.File, error)
}

func (c *arrFileChecks) openFunc() func(config.ArrIntegration, string) (*os.File, error) {
	c.mu.Lock()
	open := c.opener
	c.mu.Unlock()
	if open != nil {
		return open
	}
	return openMappedArrFile
}

func arrMappingKey(row config.ArrIntegration) string {
	return strings.Join([]string{row.URL, row.ArrPath, row.EtherPath, row.ArrMountPath, row.EtherMountPath}, "\x00")
}

func (a *App) recordArrFileOpen(row config.ArrIntegration, raw string, f *os.File, err error) {
	var failed unreachableArrFile
	switch {
	case err == nil && !arrStreamLink(raw) && !arrStreamLink(f.Name()):
		a.arrFileChecks.record(row, raw, failed)
	case errors.As(err, &failed):
		a.arrFileChecks.record(row, raw, failed)
		if a.log != nil {
			a.log.Debug("Mapped Arr file is unreachable", "connection", row.ID, "path", failed.path, "symlink_target", failed.symlink)
		}
	}
}

func (a *App) checkArrFile(row config.ArrIntegration, raw string) (*os.File, error) {
	return a.checkArrFileContext(context.Background(), row, raw)
}

func (a *App) checkArrFileContext(ctx context.Context, row config.ArrIntegration, raw string) (*os.File, error) {
	open := a.arrFileChecks.openFunc()
	if ctx == nil || ctx.Done() == nil {
		f, err := open(row, raw)
		a.recordArrFileOpen(row, raw, f, err)
		return f, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	type result struct {
		f   *os.File
		err error
	}
	ch := make(chan result, 1)
	go func() {
		f, err := open(row, raw)
		ch <- result{f: f, err: err}
	}()
	select {
	case res := <-ch:
		a.recordArrFileOpen(row, raw, res.f, res.err)
		return res.f, res.err
	case <-ctx.Done():
		go func() {
			if res := <-ch; res.f != nil {
				_ = res.f.Close()
			}
		}()
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			failed := unreachableArrFile{path: mappedArrHostPath(row, raw)}
			a.arrFileChecks.record(row, raw, failed)
			if a.log != nil {
				a.log.Debug("Mapped Arr file timed out", "connection", row.ID, "path", failed.path)
			}
		}
		return nil, ctx.Err()
	}
}

// Record at most the most recently probed files for a connection. Only real
// source checks update this view, and changing a mapping clears its history.
func (c *arrFileChecks) record(row config.ArrIntegration, raw string, failure unreachableArrFile) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.connections == nil {
		c.connections = make(map[string]*arrCheckedConnection)
	}
	state := c.connections[row.ID]
	key := arrMappingKey(row)
	if state == nil || state.mapping != key {
		state = &arrCheckedConnection{mapping: key, files: make(map[string]arrCheckedFile)}
		c.connections[row.ID] = state
	}
	state.sequence++
	if _, exists := state.files[raw]; !exists && len(state.files) >= maxArrCheckedFiles {
		oldest, sequence := "", state.sequence
		for file, result := range state.files {
			if result.sequence < sequence {
				oldest, sequence = file, result.sequence
			}
		}
		delete(state.files, oldest)
	}
	state.files[raw] = arrCheckedFile{failed: failure, sequence: state.sequence}
}

func (c *arrFileChecks) status(row config.ArrIntegration) *arrFileStatus {
	c.mu.Lock()
	defer c.mu.Unlock()
	state := c.connections[row.ID]
	if state == nil || state.mapping != arrMappingKey(row) {
		return nil
	}
	var status arrFileStatus
	var latest uint64
	for _, result := range state.files {
		if result.failed.path == "" {
			status.Reachable++
			continue
		}
		status.Unreachable++
		if result.sequence > latest {
			latest = result.sequence
			status.ExamplePath = result.failed.path
			status.SymlinkTarget = result.failed.symlink
		}
	}
	return &status
}

func (c *arrFileChecks) clear(id string) {
	c.mu.Lock()
	delete(c.connections, id)
	c.mu.Unlock()
}
