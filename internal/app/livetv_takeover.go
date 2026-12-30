package app

import (
	"context"
	"errors"
	"net/http"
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

	mu       sync.Mutex
	current  string
	position livetv.Continuation
	opening  chan struct{}
	cancel   context.CancelFunc
	expire   *time.Timer
	stopped  bool
}

func (a *App) rememberTune(in liveTVWorkRequest, info frontend.LiveTVSessionInfo) {
	in.target, in.viewer = nil, nil
	p := &routedPlay{tune: in, id: info.ID, current: info.ID, subscription: info.SubscriptionID}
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
		if next > p.position.Next {
			p.position = livetv.Continuation{Next: next, Disc: disc}
		}
	}
}

// A failed request is only suspicion. Ask about this exact session on a
// fresh connection. Never turn a successful "stopped" answer into a new tune.
func (a *App) lostLiveWorker(ctx context.Context, id string) bool {
	start := time.Now()
	for ctx.Err() == nil {
		check, cancel := context.WithTimeout(ctx, time.Second)
		_, err := sendLiveTVWorker[bool](check, a, "running", liveTVWorkRequest{ID: id})
		cancel()
		if err == nil {
			return false
		}
		if errors.Is(err, outbound.ErrEndpointUnavailable) || sockerr.IsConnReset(err) || time.Since(start) >= 3*time.Second {
			return true
		}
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
			return false
		case <-time.After(250 * time.Millisecond):
		}
	}
	return false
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
	p.mu.Unlock()
	ctx = context.WithValue(ctx, liveRetryKey{}, retry)
	ctx = livetv.WithContinuation(ctx, retry.position)
	for ctx.Err() == nil {
		u, err := a.liveTVViewer(ctx, in.ViewerID, in.Delegated)
		if err != nil || !a.cfg.Get().LiveTV.AppsOffered() {
			return
		}
		local, info, err, handled := a.routeLiveTune(ctx, u, in.ID, in.Direct, in.Caps, in.Session)
		if !handled {
			local = livetv.WithViewerRoute(local, liveRoute(a.cluster.Self()), true, a.endPreviousLive)
			if in.Direct != nil {
				info.ID, _, err = (sessionLive{app: a, service: a.livetv}).tuneDirectHere(local, u, in.Direct, in.Caps, in.Session)
			} else {
				info, err = a.livetv.Frontend().TuneWithSession(local, u, in.ID, in.Caps, in.Session)
			}
		}
		if err == nil {
			p.mu.Lock()
			stopped := p.stopped
			if !stopped {
				p.current = info.ID
			}
			p.mu.Unlock()
			if stopped {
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

func callLiveTVWorker[T any](ctx context.Context, a *App, method string, in liveTVWorkRequest) (out T, err error) {
	id := in.ID
	if method == "allowed-session" {
		id = in.Session
	}
	p, current := a.routedPlay(id)
	if p == nil || in.target != nil {
		return sendLiveTVWorker[T](ctx, a, method, in)
	}
	if method == "owner-stop" || method == "stop" && in.ViewerID == p.tune.ViewerID {
		a.forgetTune(p)
		p.mu.Lock()
		current = p.current
		p.mu.Unlock()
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
		out, err = sendLiveTVWorker[T](ctx, a, method, in)
	}
	if method == "allowed-session" && in.ViewerID == p.tune.ViewerID && errors.Is(err, core.ErrNotAvailable) && a.recoverLive(ctx, p, current) {
		in.Session = id
		return callLiveTVWorker[T](ctx, a, method, in)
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
	} else if err := a.relayLiveTV(pw, r, liveTVWorkerPath+"media/"+action, "", &in); err != nil {
		if in.ViewerID == p.tune.ViewerID && a.recoverLive(r.Context(), p, id) {
			_, next := a.routedPlay(p.id)
			return a.serveRoutedPlay(w, r, action, in, p, next)
		}
		return err
	}
	if pw.playlist {
		p.playlist(id, pw.buf.Bytes())
	}
	pw.finish()
	return nil
}
