package livetv

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
)

// A routed session has a version 8 UUID with a worker hint and 74 random
// bits. Native players require UUIDs. The hint only locates a server. The
// private connection authenticates the boot and the worker checks the viewer.
func ViewerRoute(node, boot string) string {
	sum := sha256.Sum256([]byte(node + "\x00" + boot))
	return hex.EncodeToString(sum[:6])
}

func SessionRoute(id string) string {
	if len(id) != 36 || id[14] != '8' || id[23] != '-' {
		return ""
	}
	return id[24:]
}

type viewerRoute struct {
	tag     string
	checked bool
}

// WithViewerRoute marks viewer tunes in a cluster using private delivery.
// The public server has already applied its upload cap to forwarded tunes.
func WithViewerRoute(ctx context.Context, tag string, checked bool) context.Context {
	return context.WithValue(ctx, viewerRoute{}, viewerRoute{tag, checked})
}

func uploadChecked(ctx context.Context) bool {
	route, _ := ctx.Value(viewerRoute{}).(viewerRoute)
	return route.checked
}

func viewerSessionID(ctx context.Context) string {
	id := liveSessionID()
	if r, ok := ctx.Value(viewerRoute{}).(viewerRoute); ok && len(r.tag) == 12 {
		return id[:14] + "8" + id[15:24] + r.tag
	}
	return id
}

func (s *Service) HasRoutedViewer() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id := range s.sessions {
		if SessionRoute(id) != "" {
			return true
		}
	}
	return false
}

// Plex also sends numeric subscription keys. Independent worker counters
// can give a viewer the same key twice. Keep routed keys below the DVR range.
func subscriptionID(id string, local int64) int64 {
	if SessionRoute(id) == "" {
		return local
	}
	sum := sha256.Sum256([]byte(id))
	return 1<<50 | int64(binary.BigEndian.Uint64(sum[:8])&((1<<50)-1))
}

// KeepsLiveInput reports whether this server already serves the channel
// (including a recording), or holds the only line it could use. Admission
// here can share the input, replace a device or explain why the line is busy.
func (s *Service) KeepsLiveInput(ctx context.Context, id string) bool {
	if id == "" {
		return false
	}
	s.mu.Lock()
	sessions := make([]*session, 0, len(s.sessions))
	for _, ss := range s.sessions {
		if ss.info.Channel.ID == id && !ss.parked() {
			s.mu.Unlock()
			return true
		}
		sessions = append(sessions, ss)
	}
	s.mu.Unlock()
	taps := &s.inputRelay.taps
	if len(sessions) == 0 {
		taps.mu.Lock()
		kept := len(taps.kept) > 0
		taps.mu.Unlock()
		if !kept {
			return false
		}
	}
	ch, err := s.Channel(ctx, id)
	if err != nil {
		return false
	}
	source := lineAccount(ch)
	if source == "" || s.sourceConnectionLimit(ctx, source) != 1 {
		return false
	}
	for _, ss := range sessions {
		ss.mu.Lock()
		holds := ss.holdsAccountLocked(source)
		ss.mu.Unlock()
		if holds {
			return true
		}
	}
	taps.mu.Lock()
	defer taps.mu.Unlock()
	return len(taps.kept[source]) != 0
}
