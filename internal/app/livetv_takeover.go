package app

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/livetv"
	"github.com/braedonsaunders/ether/internal/nodewire/outbound"
	"github.com/braedonsaunders/ether/internal/sockerr"
)

// Only the server that admitted the viewer can replay that tune. The public
// address remains valid even when the replacement has a different worker ID.
type routedPlay struct {
	tune         liveTVWorkRequest
	id           string
	subscription int64
	format       liveFormat

	mu       sync.Mutex
	current  string
	started  time.Time
	grant    string // session-scoped media grant on the original playlist
	position livetv.Continuation
	opening  chan struct{}
	cancel   context.CancelFunc
	expire   *time.Timer
	stopped  bool
}

type liveFormat struct {
	container, video, audio string
}

func outputFormat(info *core.MediaInfo) (f liveFormat) {
	// An unprobed HLS passthrough has no codec decision on either end.
	if info == nil {
		return
	}
	f.container = info.Container
	if v := info.Video(); v != nil {
		f.video = v.Codec
	}
	for _, s := range info.Streams {
		if s.Type == "audio" {
			f.audio = s.Codec
			break
		}
	}
	return
}

func (a *App) forgetPrevious(user int64, caps core.ClientCaps, pressed time.Time) {
	a.livePlays.Range(func(_, v any) bool {
		p := v.(*routedPlay)
		if livetv.ReplacesViewer(p.tune.ViewerID, p.tune.Caps, p.tune.Choices.Pressed, user, caps, pressed) {
			a.forgetTune(p)
		}
		return true
	})
}

// Only the entry server knows the player's old address. Other servers
// use the current ID directly, including for Activity and owner Stop.
func (a *App) publicPlay(id string) *routedPlay {
	var match *routedPlay
	a.livePlays.Range(func(_, v any) bool {
		p := v.(*routedPlay)
		p.mu.Lock()
		if p.current == id && !p.stopped {
			match = p
		}
		p.mu.Unlock()
		return match == nil
	})
	return match
}

func (a *App) rememberTune(in liveTVWorkRequest, info frontend.LiveTVSessionInfo) {
	in.target, in.viewer = nil, nil
	p := &routedPlay{tune: in, id: info.ID, current: info.ID, started: info.StartedAt, subscription: info.SubscriptionID, format: outputFormat(info.MediaInfo)}
	p.expire = time.AfterFunc(core.PausedSessionRetention, func() { a.forgetTune(p) })
	a.livePlays.Store(p.id, p)
}

func (a *App) forgetTune(p *routedPlay) {
	a.livePlays.CompareAndDelete(p.id, p)
	p.mu.Lock()
	defer p.mu.Unlock()
	p.stopped = true
	p.expire.Stop()
	if p.cancel != nil {
		p.cancel()
	}
}

func (a *App) routedPlay(id string) (*routedPlay, string) {
	if a != nil && livetv.SessionRoute(id) != "" {
		if v, ok := a.livePlays.Load(id); ok {
			p := v.(*routedPlay)
			p.mu.Lock()
			defer p.mu.Unlock()
			return p, p.current
		}
	}
	return nil, id
}

func (p *routedPlay) playlist(id string, body []byte) {
	list := string(body)
	count := strings.Count(list, "#EXTINF:")
	if count == 0 {
		return
	}
	number := func(tag string) int64 {
		_, rest, _ := strings.Cut(list, tag)
		n, _, _ := strings.Cut(rest, "\n")
		v, _ := strconv.ParseInt(strings.TrimSpace(n), 10, 64)
		return v
	}
	next := number("#EXT-X-MEDIA-SEQUENCE:") + int64(count)
	disc := number("#EXT-X-DISCONTINUITY-SEQUENCE:") + int64(strings.Count(list, "#EXT-X-DISCONTINUITY\n")) + 1
	p.mu.Lock()
	defer p.mu.Unlock()
	if id == p.current && !p.stopped {
		p.expire.Reset(core.PausedSessionRetention)
		if id == p.id && p.grant == "" {
			for _, line := range strings.Split(list, "\n") {
				if strings.HasPrefix(line, "#") || !strings.Contains(line, frontend.StreamGrantParam+"=") {
					continue
				}
				if u, e := url.Parse(line); e == nil {
					p.grant = u.Query().Get(frontend.StreamGrantParam)
				}
				break
			}
		}
		if next > p.position.Next {
			p.position = livetv.Continuation{Next: next, Disc: disc}
		}
	}
}

// A failed request is only suspicion. Ask about this exact session on a
// fresh connection. Never turn a successful "stopped" answer into a new tune.
func (a *App) lostLiveWorker(ctx context.Context, id string) bool {
	ctx, done := context.WithTimeout(ctx, 3*time.Second)
	defer done()
	var previousRefusal bool
	for ctx.Err() == nil {
		check, cancel := context.WithTimeout(ctx, time.Second)
		running, err := sendLiveTVWorker[bool](check, a, "running", liveTVWorkRequest{ID: id})
		cancel()
		if err == nil {
			if !running {
				a.cleanupLiveTVSession(id)
			}
			return false
		}
		refused := errors.Is(err, outbound.ErrEndpointUnavailable) || sockerr.IsConnReset(err)
		if refused && previousRefusal {
			return true
		}
		previousRefusal = refused
		if nodes, e := a.cluster.Nodes(ctx); e == nil {
			found := false
			for _, n := range nodes {
				if n.Live && liveRoute(n) == livetv.SessionRoute(id) {
					found = true
					break
				}
			}
			if !found {
				return true
			}
		}
		select {
		case <-ctx.Done():
		case <-time.After(250 * time.Millisecond):
		}
	}
	return errors.Is(ctx.Err(), context.DeadlineExceeded)
}

// One attempt per play, shared by overlapping media and access requests.
// A busy line can outlive the HTTP request. Its normal claim still applies.
func (a *App) recoverLive(ctx context.Context, p *routedPlay, id string) bool {
	if ctx.Err() != nil || !a.liveSessionRemote(id) {
		return false
	}
	p.mu.Lock()
	if p.stopped || p.current != id {
		changed := !p.stopped
		p.mu.Unlock()
		return changed
	}
	if p.opening == nil {
		job, done, ok := a.background.Enter(context.Background())
		if !ok {
			p.mu.Unlock()
			return false
		}
		job, cancel := context.WithTimeout(job, livetv.LoginPlaceFor+15*time.Second)
		p.opening, p.cancel = make(chan struct{}), cancel
		go func() {
			defer done()
			defer cancel()
			defer func() {
				p.mu.Lock()
				close(p.opening)
				p.opening, p.cancel = nil, nil
				p.mu.Unlock()
			}()
			if a.lostLiveWorker(job, id) {
				a.reopenLive(job, p, id)
			}
		}()
	}
	wait := p.opening
	p.mu.Unlock()
	select {
	case <-ctx.Done():
		return false
	case <-time.After(5 * time.Second):
		return false
	case <-wait:
		p.mu.Lock()
		defer p.mu.Unlock()
		return !p.stopped && p.current != id
	}
}

type liveRetry struct {
	skip     string
	position livetv.Continuation
}
type liveRetryKey struct{}

func (a *App) reopenLive(ctx context.Context, p *routedPlay, id string) {
	in := p.tune
	ctx = in.tuneContext(ctx)
	p.mu.Lock()
	retry := liveRetry{livetv.SessionRoute(id), p.position}
	started := p.started
	p.mu.Unlock()
	if started.IsZero() {
		started = in.Choices.Pressed
	}
	ctx = context.WithValue(ctx, liveRetryKey{}, retry)
	ctx = livetv.WithContinuation(ctx, retry.position)
	for ctx.Err() == nil {
		// A switch through another entry may have outlived the worker
		// and its expiry notice. Only a newer tune can displace this one.
		if a.playback != nil && in.Caps.ClientID != "" {
			for _, next := range a.playback.NewerChannels(ctx, in.ViewerID, in.Caps.ClientID, started) {
				if next.ID != id && next.ID != p.id && livetv.ReplacesViewer(in.ViewerID, in.Caps, started, next.UserID, next.Client, next.StartedAt) {
					a.cleanupLiveTVSession(id)
					return
				}
			}
		}
		u, err := a.liveTVViewer(ctx, in.ViewerID, in.Delegated)
		if err != nil || !a.cfg.Get().LiveTV.AppsOffered() {
			return
		}
		local, info, err, handled := a.routeLiveTune(ctx, u, in.ID, in.Direct, in.Caps, in.Session)
		if !handled {
			local = livetv.WithViewerRoute(local, liveRoute(a.cluster.Self()), true, a.endPreviousLive)
			if in.Direct != nil {
				info.ID, info.MediaInfo, err = (sessionLive{app: a, service: a.livetv}).tuneDirectHere(local, u, in.Direct, in.Caps, in.Session)
			} else {
				info, err = a.livetv.Frontend().TuneWithSession(local, u, in.ID, in.Caps, in.Session)
			}
		}
		if err == nil {
			p.mu.Lock()
			stopped := p.stopped || outputFormat(info.MediaInfo) != p.format
			if !stopped {
				p.current, p.started = info.ID, info.StartedAt
			}
			a.retireLiveWorker(id, in.ViewerID)
			p.mu.Unlock()
			if stopped {
				a.forgetTune(p)
				a.cleanupLiveTVSession(p.id)
				c, done := context.WithTimeout(context.Background(), 2*time.Second)
				defer done()
				_ = (sessionLive{app: a, service: a.livetv}).Stop(c, u, info.ID)
			}
			return
		}
		if !errors.Is(err, livetv.ErrProviderBusy) && !errors.Is(err, core.ErrStreamLimit) {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}

// A private network failure can leave the old worker serving this viewer.
// The cluster notice can still reach it. Retry the exact ID independently
// of the player and its public mapping until this boot confirms the stop.
func (a *App) retireLiveWorker(id string, viewer int64) {
	a.retiringLive.Store(id, struct{}{})
	if !a.background.Start(func(ctx context.Context) {
		defer a.retiringLive.Delete(id)
		ctx, cancel := context.WithTimeout(ctx, core.PausedSessionRetention)
		defer cancel()
		a.sendLiveTVNotice(ctx, liveTVNotice{Kind: "superseded", Session: id, ViewerID: viewer})
		for delay := time.Second; a.retiringWorker(id) && !a.stopOldWorker(ctx, id); delay = min(delay*2, 5*time.Second) {
			select {
			case <-ctx.Done():
				return
			case <-time.After(delay):
			}
		}
	}) {
		a.retiringLive.Delete(id)
	}
}

func (a *App) retiringWorker(id string) bool {
	_, ok := a.retiringLive.Load(id)
	return ok
}

func (a *App) stopOldWorker(ctx context.Context, id string) bool {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	nodes, err := a.cluster.Nodes(ctx)
	if err != nil {
		return false
	}
	for _, n := range nodes {
		if n.Live && liveRoute(n) == livetv.SessionRoute(id) {
			// Bypass the public mapping, which now addresses the replacement.
			_, err = sendLiveTVWorker[any](ctx, a, "owner-stop", liveTVWorkRequest{ID: id, target: &n})
			return err == nil || errors.Is(err, core.ErrNotFound)
		}
	}
	return true // The original boot has left membership.
}

// A connected socket can go silent. Check the worker separately while
// waiting for headers. Slow media from a responsive worker keeps its normal
// deadlines. Once bytes arrive we cannot replay this response.
func (a *App) watchLiveReply(ctx context.Context, p *routedPlay, id string) (context.Context, func()) {
	call, cancel := context.WithCancel(ctx)
	check := time.AfterFunc(time.Second, func() {
		if a.recoverLive(call, p, id) {
			cancel()
			return
		}
		p.mu.Lock()
		pending := p.opening != nil || p.stopped
		p.mu.Unlock()
		if pending {
			cancel()
		}
	})
	traced := httptrace.WithClientTrace(call, &httptrace.ClientTrace{GotFirstResponseByte: func() { check.Stop() }})
	return traced, func() { check.Stop(); cancel() }
}

func callLiveTVWorker[T any](ctx context.Context, a *App, method string, in liveTVWorkRequest) (out T, err error) {
	id := in.ID
	if method == "allowed-session" {
		id = in.Session
	}
	p, current := a.routedPlay(id)
	if p == nil || in.target != nil {
		return sendLiveTVWorker[T](ctx, a, method, in)
	}
	stop := method == "owner-stop" || method == "stop" && in.ViewerID == p.tune.ViewerID
	if stop {
		p.mu.Lock()
		opening := p.opening != nil && p.current == current
		if opening {
			p.stopped = true
			p.cancel()
		}
		current = p.current
		p.mu.Unlock()
		if opening {
			a.forgetTune(p)
		}
	}
	if method == "allowed-session" {
		in.Session = current
	} else {
		in.ID = current
	}
	if !a.liveSessionRemote(current) {
		v, e := a.liveTVControl(ctx, method, in)
		out, _ = v.(T)
		err = e
	} else {
		call := ctx
		if method == "running" {
			// A lazy open asks this before serving the playlist. Uncertain
			// means still running. The media request drives recovery.
			var cancel context.CancelFunc
			call, cancel = context.WithTimeout(ctx, time.Second)
			defer cancel()
		}
		if method == "allowed-session" && in.ViewerID == p.tune.ViewerID {
			var cancel func()
			call, cancel = a.watchLiveReply(ctx, p, current)
			defer cancel()
		}
		out, err = sendLiveTVWorker[T](call, a, method, in)
		if method == "allowed-session" && call.Err() != nil && ctx.Err() == nil {
			if _, next := a.routedPlay(id); next != current {
				in.Session = id
				return callLiveTVWorker[T](ctx, a, method, in)
			}
			return out, core.ErrNotAvailable
		}
	}
	if stop && (err == nil || errors.Is(err, core.ErrNotFound)) {
		a.forgetTune(p)
		if a.retiringWorker(id) && a.stopOldWorker(ctx, id) {
			a.retiringLive.Delete(id)
		}
	}
	if method == "allowed-session" && in.ViewerID == p.tune.ViewerID && (errors.Is(err, core.ErrNotAvailable) || errors.Is(err, context.DeadlineExceeded)) {
		if a.recoverLive(ctx, p, current) {
			in.Session = id
			return callLiveTVWorker[T](ctx, a, method, in)
		}
		if found, _ := a.routedPlay(id); found == nil {
			return out, core.ErrNotFound
		}
	}
	if info, ok := any(&out).(*frontend.LiveTVSessionInfo); ok && err == nil {
		info.ID, info.SubscriptionID = p.id, p.subscription
	}
	return out, err
}

func (a *App) serveRoutedPlay(w http.ResponseWriter, r *http.Request, action string, in liveTVMediaRequest, p *routedPlay, id string) error {
	in.ID = id
	pw := &livePlaylistWriter{ResponseWriter: w, from: []byte("/livetv/sessions/" + id + "/"), to: []byte("/livetv/sessions/" + p.id + "/")}
	if !a.liveSessionRemote(id) {
		a.serveRelayedLiveTV(pw, r, action, in)
	} else {
		call := r.Context()
		if in.ViewerID == p.tune.ViewerID {
			var done func()
			call, done = a.watchLiveReply(call, p, id)
			defer done()
		}
		if err := a.relayLiveTV(pw, r.WithContext(call), liveTVWorkerPath+"media/"+action, "", &in); err != nil {
			if in.ViewerID == p.tune.ViewerID && (call.Err() != nil || a.recoverLive(call, p, id)) {
				if found, next := a.routedPlay(p.id); found == p && next != id {
					return a.serveRoutedPlay(w, r, action, in, p, next)
				}
			}
			if found, _ := a.routedPlay(p.id); found == nil {
				http.Error(w, "Live session ended", http.StatusGone)
				return nil
			}
			return err
		}
	}
	if pw.playlist {
		p.playlist(id, pw.buf.Bytes())
	}
	pw.finish()
	return nil
}
