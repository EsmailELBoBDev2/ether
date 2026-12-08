package app

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
)

const (
	maxArrCheckedFiles         = 256
	maxArrFileCheckConcurrency = 16
)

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
	sem         chan struct{}
	opener      func(config.ArrIntegration, string, bool) (openedArrFile, error)
}

func arrMappingKey(row config.ArrIntegration) string {
	return strings.Join([]string{row.URL, row.ArrPath, row.EtherPath, row.ArrMountPath, row.EtherMountPath}, "\x00")
}

func (c *arrFileChecks) openFunc() func(config.ArrIntegration, string, bool) (openedArrFile, error) {
	c.mu.Lock()
	fn := c.opener
	c.mu.Unlock()
	if fn != nil {
		return fn
	}
	return openMappedArrFileWithOptions
}

func (c *arrFileChecks) acquire(ctx context.Context) bool {
	c.mu.Lock()
	if c.sem == nil {
		c.sem = make(chan struct{}, maxArrFileCheckConcurrency)
	}
	sem := c.sem
	c.mu.Unlock()
	select {
	case sem <- struct{}{}:
		return true
	case <-ctx.Done():
		return false
	}
}

func (c *arrFileChecks) release() {
	c.mu.Lock()
	sem := c.sem
	c.mu.Unlock()
	if sem != nil {
		<-sem
	}
}

func (a *App) recordArrFileOpen(row config.ArrIntegration, raw string, opened openedArrFile, err error) {
	var failed unreachableArrFile
	switch {
	case err == nil && !opened.strm:
		a.arrFileChecks.record(row, raw, failed)
	case errors.As(err, &failed):
		a.arrFileChecks.record(row, raw, failed)
		if a.log != nil {
			a.log.Debug("Mapped Arr file is unreachable", "connection", row.ID, "path", failed.path, "symlink_target", failed.symlink)
		}
	}
}

func (a *App) checkArrFile(row config.ArrIntegration, raw string) (*os.File, error) {
	opened, err := a.checkArrFileContext(context.Background(), row, raw, false, nil)
	return opened.file, err
}

func (a *App) checkArrFileContext(ctx context.Context, row config.ArrIntegration, raw string, skipSTRM bool, inspect func(openedArrFile) error) (openedArrFile, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return openedArrFile{}, err
	}
	skipSTRM = skipSTRM || core.IsBackgroundFileProbe(ctx)
	checkCtx, cancel := context.WithTimeout(ctx, core.LocalFileProbeTimeout(ctx))
	defer cancel()
	defer func() {
		if errors.Is(checkCtx.Err(), context.DeadlineExceeded) {
			core.NoteSearchIncomplete(ctx)
		}
	}()
	if !a.arrFileChecks.acquire(checkCtx) {
		return openedArrFile{}, checkCtx.Err()
	}
	if err := checkCtx.Err(); err != nil {
		a.arrFileChecks.release()
		return openedArrFile{}, err
	}
	open := a.arrFileChecks.openFunc()
	type result struct {
		opened openedArrFile
		err    error
	}
	ch := make(chan result)
	go func() {
		defer a.arrFileChecks.release()
		opened, err := open(row, raw, skipSTRM)
		if err == nil && inspect != nil && checkCtx.Err() == nil {
			err = inspect(opened)
		}
		if err != nil && opened.file != nil {
			_ = opened.file.Close()
			opened.file = nil
		}
		select {
		case ch <- result{opened: opened, err: err}:
		case <-checkCtx.Done():
			if opened.file != nil {
				_ = opened.file.Close()
			}
		}
	}()
	select {
	case res := <-ch:
		if err := checkCtx.Err(); err != nil {
			if res.opened.file != nil {
				_ = res.opened.file.Close()
			}
			return openedArrFile{}, err
		}
		a.recordArrFileOpen(row, raw, res.opened, res.err)
		return res.opened, res.err
	case <-checkCtx.Done():
		return openedArrFile{}, checkCtx.Err()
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
