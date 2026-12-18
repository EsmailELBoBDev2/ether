package plex

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend"
)

// maxGUIDResolves bounds the number of plex.tv identities accepted into the
// background queue at once.
const maxGUIDResolves = 64

type guidResolution struct {
	started bool // Protected by guidResolveMu.
	done    chan struct{}
	key     frontend.RatingKey
	err     error
}

func (s *Server) resolveGUID(ctx context.Context, guid string) (frontend.RatingKey, error) {
	guidSrc := s.libraryGUIDs()
	if guidSrc == nil {
		return 0, frontend.ErrNotAvailable
	}
	s.guidResolveMu.Lock()
	if s.guidResolveClosed {
		s.guidResolveMu.Unlock()
		return 0, frontend.ErrNotAvailable
	}
	if s.guidResolving == nil {
		s.guidResolving = map[string]*guidResolution{}
	}
	result := s.guidResolving[guid]
	if result == nil {
		if len(s.guidResolving) >= maxGUIDResolves {
			s.guidResolveMu.Unlock()
			return 0, frontend.ErrDetailPending
		}
		result = &guidResolution{done: make(chan struct{})}
		s.guidResolving[guid] = result
	}
	if !result.started {
		// Claim a queued lookup before the batch reaches it, or start a
		// lookup of our own. Only a lookup already underway can make us wait.
		result.started = true
		s.wg.Add(1)
		s.guidResolveMu.Unlock()
		go func() {
			defer s.wg.Done()
			s.lookupGUID(s.ctx, guidSrc, guid, result)
		}()
	} else {
		s.guidResolveMu.Unlock()
	}
	wait, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	coldShow := strings.HasPrefix(guid, "plex://show/")
	select {
	case <-result.done:
		if coldShow && errors.Is(result.err, context.DeadlineExceeded) && ctx.Err() == nil {
			return 0, frontend.ErrDetailPending
		}
		return result.key, result.err
	case <-wait.Done():
		if coldShow && ctx.Err() == nil {
			return 0, frontend.ErrDetailPending
		}
		return 0, wait.Err()
	}
}

func (s *Server) lookupGUID(parent context.Context, guidSrc frontend.LibraryGUIDs, guid string, result *guidResolution) {
	budget := 2 * time.Minute
	if strings.HasPrefix(guid, "plex://show/") {
		budget = 3 * time.Minute
		parent = core.WithColdPublicationWait(parent, 2*time.Minute)
	}
	ctx, cancel := context.WithTimeout(parent, budget)
	defer cancel()
	var key frontend.RatingKey
	err := ctx.Err()
	if err == nil {
		key, err = guidSrc.Lookup(ctx, guid)
	}
	if err != nil {
		s.log.Debug("plex identity unresolved", "guid", guid, "err", err)
	}
	s.guidResolveMu.Lock()
	defer s.guidResolveMu.Unlock()
	result.key, result.err = key, err
	delete(s.guidResolving, guid)
	close(result.done)
}

// resolveGUIDsLater verifies and stores missing mappings away from metadata
// requests. Batch reads can use the mappings the next time they ask.
func (s *Server) resolveGUIDsLater(guids []string) {
	guidSrc := s.libraryGUIDs()
	if guidSrc == nil || len(guids) == 0 {
		return
	}
	type job struct {
		guid   string
		result *guidResolution
	}
	s.guidResolveMu.Lock()
	if s.guidResolveClosed {
		s.guidResolveMu.Unlock()
		return
	}
	if s.guidResolving == nil {
		s.guidResolving = map[string]*guidResolution{}
	}
	var queued []job
	for _, guid := range guids {
		if len(s.guidResolving) >= maxGUIDResolves {
			break
		}
		if s.guidResolving[guid] == nil {
			result := &guidResolution{done: make(chan struct{})}
			s.guidResolving[guid] = result
			queued = append(queued, job{guid, result})
		}
	}
	if len(queued) == 0 {
		s.guidResolveMu.Unlock()
		return
	}
	s.wg.Add(1)
	s.guidResolveMu.Unlock()
	go func() {
		defer s.wg.Done()
		ctx, cancel := context.WithTimeout(s.ctx, 3*time.Minute)
		defer cancel()
		for _, j := range queued {
			s.guidResolveMu.Lock()
			if j.result.started {
				s.guidResolveMu.Unlock()
				continue
			}
			j.result.started = true
			s.guidResolveMu.Unlock()
			s.lookupGUID(ctx, guidSrc, j.guid, j.result)
		}
	}()
}
