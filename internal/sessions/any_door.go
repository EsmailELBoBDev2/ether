package sessions

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"github.com/braedonsaunders/ether/internal/clusterplayback/playstate"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/transcode"
)

type filmBinding struct {
	neutralBinding
	Release, Revision string
	Request           core.HLSRequest
}

type resourceKey struct{}

func filmResource(ctx context.Context, path string) context.Context {
	if n, ok := transcode.ParseSegmentName(path); ok && n >= 0 {
		return context.WithValue(ctx, resourceKey{}, n)
	}
	return ctx
}

func (b *Broker) saveFilm(ctx context.Context, id string, ps *core.PlaySession, q core.HLSRequest, hs core.HLSSession) error {
	store := b.deps.Plays
	if store == nil || ps == nil {
		return nil
	}
	b.mu.Lock()
	s := b.sessions[id]
	if s == nil || s.live || s.public.Protocol != "jellyfin" || (!store.Enabled() && s.playRecord.Epoch == 0) || s.distributed {
		b.mu.Unlock()
		return nil
	}
	snapshot := s.snapshotBinding()
	p := s.playRecord
	b.mu.Unlock()
	if ownsDistributed(b.deps.DistributedHLS, id) {
		return nil
	}
	binding, ok := b.bindings.Get(id)
	if !ok {
		return core.ErrNotAvailable
	}
	snapshot.Binding = *binding
	snapshot.Public.Media = nil
	q.InputLease, q.InputURL, q.Info = nil, "", core.MediaInfo{}
	if gen, ok := hs.(interface{ HLSMediaGeneration() string }); ok {
		q.MediaGeneration = gen.HLSMediaGeneration()
	}
	if p.Epoch == 0 {
		p = playstate.PlayRecord{Kind: string(snapshot.Public.Protocol), ID: id, Viewer: snapshot.Public.ViewerID, Device: snapshot.Public.Device.ID}
	}
	var err error
	p.Payload, err = json.Marshal(filmBinding{neutralBinding: snapshot, Release: ps.SourceReleaseID(), Revision: sourceRevision(ps), Request: q})
	if err != nil {
		return err
	}
	p, err = store.Save(ctx, p)
	if err != nil {
		return err
	}
	p.Payload = nil
	b.mu.Lock()
	if b.sessions[id] == s {
		s.playRecord = p
		b.mu.Unlock()
		return nil
	}
	b.mu.Unlock()
	_ = store.Stop(context.WithoutCancel(ctx), p)
	return core.ErrNotFound
}

func (b *Broker) restoreFilm(ctx context.Context, id string, access *frontend.SessionAccess, grant, protocol string) (result error) {
	store := b.deps.Plays
	if store == nil || protocol != "jellyfin" {
		return core.ErrNotFound
	}
	unlock, err := b.gates.Acquire(ctx, "broker/restore/"+id)
	if err != nil {
		return err
	}
	defer unlock()
	b.mu.Lock()
	present := b.sessions[id] != nil
	b.mu.Unlock()
	if present {
		return nil
	}
	p, err := store.Lookup(ctx, protocol, id)
	if err != nil {
		return err
	}
	defer func() {
		if result != nil && b.deps.Logger != nil {
			b.deps.Logger.Warn("restore film", "session", id, "error", result)
		}
	}()
	var snap filmBinding
	if json.Unmarshal(p.Payload, &snap) != nil || snap.Version != 1 {
		return core.ErrNotAvailable
	}
	s := snap.session()
	pub := s.public
	if pub.ID != id || string(pub.Protocol) != protocol || pub.ViewerID != p.Viewer || pub.Device.ID != p.Device || s.grant == "" || snap.Binding.ID != id || snap.Binding.PlayID != s.playID || snap.Binding.Key != pub.Item || s.clientID != clientKey(pub.Protocol, pub.Device) {
		return core.ErrUnauthorized
	}
	if access != nil {
		v, e := b.viewer(ctx, access.Viewer)
		if e != nil {
			return e
		}
		if access.Owner {
			if !v.IsOwner || v.Delegated {
				return core.ErrUnauthorized
			}
		} else if v.ID != p.Viewer || access.Protocol != pub.Protocol || p.Device == "" || access.Device.ID != p.Device {
			return core.ErrUnauthorized
		}
		if access.Item != 0 && access.Item != pub.Item {
			return core.ErrUnauthorized
		}
	} else if subtle.ConstantTimeCompare([]byte(grant), []byte(s.grant)) != 1 {
		return core.ErrUnauthorized
	}
	viewer, err := b.deps.ActiveViewer(ctx, p.Viewer)
	if err != nil || viewer == nil || !b.currentMediaPolicy(ctx, viewer, s) {
		return core.ErrUnauthorized
	}
	p, err = store.Wait(ctx, p)
	if err != nil {
		return err
	}
	if p.Pending {
		return core.ErrNotFound
	}
	p, err = store.Claim(ctx, p)
	if err != nil {
		return err
	}
	playback, ok := b.deps.Playback.(core.SurfaceScopedPlayback)
	if !ok || snap.Release == "" || snap.Revision == "" {
		return core.ErrNotAvailable
	}
	ps, err := b.prepareSurface(ctx, playback, viewer, pub.Item, s.caps, snap.Release, true)
	if err != nil {
		return err
	}
	if ps == nil {
		return core.ErrNotAvailable
	}
	defer func() {
		if result != nil {
			b.deps.Playback.Stop(ps.ID)
		}
	}()
	if ps.SourceReleaseID() != snap.Release || sourceRevision(ps) != snap.Revision || !playback.MarkSurfaceOpened(ps.ID) {
		return core.ErrNotAvailable
	}
	if s.sourcePinned {
		pins, ok := b.deps.Playback.(core.PlaybackRevisionPin)
		if !ok {
			return core.ErrNotAvailable
		}
		if err = pins.PinSourceRevision(ctx, ps.ID, snap.Revision); err != nil {
			return err
		}
	}
	s.playID, s.public.Media, snap.Binding.PlayID = ps.ID, &ps.Info, ps.ID
	if s.format != frontend.StreamDirect {
		q := snap.Request
		if q.SessionID != id || b.deps.Transcoder == nil {
			return core.ErrNotAvailable
		}
		q.Info, q.InputURL, q.ActivitySourceID = ps.Info, b.deps.Playback.InputURL(ps.ID), ps.ID
		if n, ok := ctx.Value(resourceKey{}).(int); ok {
			q.RestartSegment = &n
		}
		q.InputLease, err = b.mintEncoderInput(ctx, ps.ID)
		if err != nil {
			return err
		}
		hs, err := b.deps.Transcoder.StartHLS(ctx, q)
		if err != nil || hs == nil {
			if q.InputLease != nil {
				q.InputLease.SealInput()
			}
			if err != nil {
				return err
			}
			return core.ErrNotAvailable
		}
		defer func() {
			if result != nil {
				b.transcodeStop(id)
			}
		}()
	}
	if !store.Current(ctx, p) {
		return core.ErrNotAvailable
	}
	if err = b.cluster.store.updateSource(ctx, pub, ps.ID, *viewer, b.deps.Now()); err != nil {
		return err
	}
	p.Payload = nil
	s.playRecord = p
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed || b.sessions[id] != nil || len(b.sessions) >= 4096 {
		return core.ErrNotAvailable
	}
	b.sessions[id] = s
	b.bindings.Put(&snap.Binding)
	b.owners.BindFor(s.ownerSurface(), p.Viewer, s.clientID, pub.Item, s.playbackID, ps.ID, true, b.deps.Now())
	lease := b.sourceLeases[ps.ID]
	if lease == nil {
		lease = &sourceLease{}
		b.sourceLeases[ps.ID] = lease
	}
	lease.sessions++
	lease.owned = true
	return nil
}
