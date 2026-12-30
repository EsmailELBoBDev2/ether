package sessions

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"

	"github.com/braedonsaunders/ether/internal/clusterplayback/playstate"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend"
)

// The broker's public ID aliases the live tune. Both use the same epoch,
// lease and Stop. The broker never opens a second source on restore.
type liveBrokerBinding struct {
	Public                          frontend.Session
	Grant, ClientID                 string
	Caps                            core.ClientCaps
	Direct                          *frontend.DirectLiveTarget
	BaseMaxHeight, KnownVideoHeight int
	Sequence                        uint64
}

func (b *Broker) bindLive(ctx context.Context, s *brokerSession) error {
	if b.deps.Plays == nil {
		return nil
	}
	backend, ok := b.deps.Live.(interface {
		BindLive(context.Context, string, string, json.RawMessage) error
	})
	if !ok {
		return nil
	}
	snap := liveBrokerBinding{Public: s.public, Grant: s.grant, ClientID: s.clientID, Caps: s.caps, Direct: s.directLive, BaseMaxHeight: s.baseMaxHeight, KnownVideoHeight: s.knownVideoHeight, Sequence: s.sequence}
	raw, err := json.Marshal(snap)
	if err != nil {
		return err
	}
	return backend.BindLive(ctx, s.playID, s.public.ID, raw)
}

func (b *Broker) restoreLiveBinding(ctx context.Context, id string, access *frontend.SessionAccess, grant, protocol string) error {
	store := b.deps.Plays
	if store == nil || b.deps.Live == nil {
		return core.ErrNotFound
	}
	rec, err := store.Lookup(ctx, "live", id)
	if err != nil {
		return err
	}
	if rec.Alias != id || id == "" {
		return core.ErrNotFound
	}
	var data struct{ Broker liveBrokerBinding }
	if json.Unmarshal(rec.Payload, &data) != nil {
		return core.ErrNotFound
	}
	snap := data.Broker
	pub := snap.Public
	if pub.ID != id || pub.ViewerID != rec.Viewer || snap.Grant == "" || snap.ClientID != rec.Device || protocol != "" && string(pub.Protocol) != protocol {
		return core.ErrUnauthorized
	}
	if access == nil {
		if subtle.ConstantTimeCompare([]byte(grant), []byte(snap.Grant)) != 1 {
			return core.ErrUnauthorized
		}
	} else {
		u, err := b.viewer(ctx, access.Viewer)
		if err != nil {
			return err
		}
		if access.Owner {
			if !u.IsOwner || u.Delegated {
				return core.ErrUnauthorized
			}
		} else if u.ID != rec.Viewer || access.Protocol != pub.Protocol || access.Device.ID == "" || access.Device.ID != pub.Device.ID {
			return core.ErrUnauthorized
		}
		if access.Item != 0 && access.Item != pub.Item {
			return core.ErrUnauthorized
		}
	}
	v, err := b.deps.ActiveViewer(ctx, rec.Viewer)
	if err != nil || v == nil || v.ID != rec.Viewer {
		return core.ErrUnauthorized
	}
	s := &brokerSession{public: pub, playID: rec.ID, live: true, grant: snap.Grant, clientID: snap.ClientID, caps: snap.Caps, directLive: snap.Direct, baseMaxHeight: snap.BaseMaxHeight, knownVideoHeight: snap.KnownVideoHeight, sequence: snap.Sequence}
	if snap.Direct != nil {
		s.public.LiveQualityUnavailable = true
	}
	if pub.Multiview != nil {
		s.multiviewGroup, s.multiviewTile = pub.Multiview.GroupID, pub.Multiview.Tile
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
	rec, err = store.Wait(ctx, rec)
	if err != nil || rec.Pending {
		return core.ErrNotFound
	}
	rec, err = store.Claim(ctx, rec)
	if errors.Is(err, playstate.ErrPending) {
		return core.ErrNotFound
	}
	if err != nil {
		return err
	}
	if !b.currentMediaPolicy(ctx, v, s) {
		return core.ErrUnauthorized
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed || len(b.sessions) >= 4096 {
		return core.ErrNotAvailable
	}
	if b.sessions[id] == nil {
		b.sessions[id] = s
	}
	return nil
}

func (b *Broker) restoreLiveScope(ctx context.Context, a frontend.SessionAccess) error {
	if b.deps.Plays == nil || a.VisibleOnly || a.Viewer == nil || a.Device.ID == "" {
		return nil
	}
	records, err := b.deps.Plays.List(ctx, "live", a.Viewer.ID, clientKey(a.Protocol, a.Device))
	if err != nil {
		return err
	}
	for _, rec := range records {
		if rec.Pending || rec.Alias == "" {
			continue
		}
		if err := b.restoreLiveBinding(ctx, rec.Alias, &a, "", string(a.Protocol)); err != nil && !errors.Is(err, core.ErrNotFound) {
			return err
		}
	}
	return nil
}
