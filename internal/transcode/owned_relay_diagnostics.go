package transcode

import (
	"fmt"
	"strings"
)

// RelayOpeningFailure is available only to in-process callers. Playlist
// responses keep their existing generic message.
func (s *Session) RelayOpeningFailure() (first error, argumentFailure bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.relayOpeningError, s.relayArgumentFailure
}

// relayArgumentError identifies errors that another run with the same
// command cannot fix. Decode errors, missing streams, and generic filter or
// encoder initialization errors can depend on the arriving media.
func relayArgumentError(stderr string) string {
	for line := range strings.SplitSeq(stderr, "\n") {
		lower := strings.ToLower(line)
		if strings.Contains(lower, "unrecognized option") ||
			strings.Contains(lower, "option not found") ||
			strings.Contains(lower, "no such filter") ||
			strings.Contains(lower, "unknown encoder") ||
			strings.Contains(lower, "error parsing global options") {
			return line
		}
	}
	return ""
}

func (s *Session) recordRelayExitLocked(r *run, err error) string {
	stderr := strings.TrimSpace(r.stderr.String())
	_, last, found := strings.Cut(stderr, "\n")
	if !found {
		last = stderr
	} else if i := strings.LastIndexByte(last, '\n'); i >= 0 {
		last = last[i+1:]
	}
	status, reason := "0", "input ended"
	if err != nil {
		status, reason = err.Error(), "encoder failed"
	}
	stopping := s.closed || r.stopped || s.cur != r
	switch {
	case stopping:
		reason = "producer stopped"
	case r.stalled:
		reason = "encoder stalled"
	case r.decodeFallback != "":
		reason = r.decodeFallback
	}
	s.log.Info("owned relay encoder exited", "run", r.seq, "reason", reason,
		"exit_status", status, "stderr", last, "segments", r.produced)
	if stopping || s.liveTarget > 0 || r.produced > 0 {
		return ""
	}
	var argumentError string
	if err != nil && !r.stalled {
		argumentError = relayArgumentError(stderr)
	}
	if s.relayOpeningError == nil {
		detail := last
		if argumentError != "" {
			detail = argumentError
		}
		if detail == "" {
			s.relayOpeningError = fmt.Errorf("%s before first segment (%s)", reason, status)
		} else {
			s.relayOpeningError = fmt.Errorf("%s before first segment (%s): %s", reason, status, detail)
		}
	}
	return argumentError
}
