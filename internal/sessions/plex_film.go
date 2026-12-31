package sessions

import (
	"context"
	"encoding/json"

	"github.com/braedonsaunders/ether/internal/clusterplayback/playstate"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend"
)

var _ frontend.PlexFilms = surface{}

func (s surface) plexFilms() *Broker {
	b, ok := s.broker.(*Broker)
	if !ok || s.protocol != "plex" || b.deps.Plays == nil {
		return nil
	}
	return b
}

func (s surface) SavePlexFilm(ctx context.Context, id, source string, plan frontend.PlexFilmPlan, q core.HLSRequest, hs core.HLSSession) error {
	b := s.plexFilms()
	if b == nil || !b.deps.Plays.Enabled() && !s.KeepsPlay(id) {
		return nil
	}
	ps, ok := b.deps.Playback.Session(source)
	if !ok || ps == nil || ps.SourceReleaseID() == "" || sourceRevision(ps) == "" {
		return nil
	}
	raw, err := json.Marshal(plan)
	if err != nil {
		return err
	}
	b.mu.Lock()
	live := b.sessions[id]
	if live == nil || live.public.Protocol != "plex" || live.playID != source || live.public.Device.ID == "" || live.clientID != live.public.Device.ID {
		b.mu.Unlock()
		return nil
	}
	if plan.Part != "" {
		if live.format != "" && live.format != frontend.StreamDirect {
			b.mu.Unlock()
			return nil
		}
		live.format = frontend.StreamDirect
	}
	live.adapterPlan = raw
	b.mu.Unlock()
	return b.saveFilm(ctx, id, ps, q, hs)
}

// Segments name the session. A Part URL names only a file, so it must
// identify a unique opening for this viewer and device.
func (s surface) PlexFilm(ctx context.Context, id string, viewer int64, device, player, part string) (frontend.PlexFilm, error) {
	var out frontend.PlexFilm
	b := s.plexFilms()
	if b == nil {
		return out, core.ErrNotFound
	}
	var records []playstate.PlayRecord
	if id != "" {
		p, err := b.deps.Plays.Lookup(ctx, "plex", id)
		if err != nil {
			return out, err
		}
		if p.ID != id {
			return out, core.ErrNotFound
		}
		records = []playstate.PlayRecord{p}
	} else {
		if viewer == 0 || device == "" || part == "" {
			return out, core.ErrNotFound
		}
		var err error
		records, err = b.deps.Plays.List(ctx, "plex", viewer, device)
		if err != nil {
			return out, err
		}
	}
	for _, p := range records {
		var snap filmBinding
		var plan frontend.PlexFilmPlan
		if json.Unmarshal(p.Payload, &snap) != nil || json.Unmarshal(snap.Adapter, &plan) != nil || snap.Public.Protocol != "plex" || snap.Public.ID != p.ID || snap.Public.ViewerID != p.Viewer || snap.Public.Device.ID != p.Device {
			return out, core.ErrNotAvailable
		}
		if plan.Part != part || player != "" && snap.PlaybackID != "" && player != snap.PlaybackID {
			continue
		}
		if out.ID != "" {
			return frontend.PlexFilm{}, core.ErrNotAvailable
		}
		out = frontend.PlexFilm{PlexFilmPlan: plan, ID: p.ID, ViewerID: p.Viewer, ClientID: p.Device, PlaybackID: snap.PlaybackID, Alias: p.Alias, Release: snap.Release, Item: snap.Public.Item, Format: snap.Format, Caps: snap.Caps, Options: snap.Opts, Request: snap.Request}
	}
	if out.ID == "" {
		return out, core.ErrNotFound
	}
	return out, nil
}

type plexOpeningKey struct{}
type plexOpening struct {
	film  frontend.PlexFilm
	start int64
}

func (s surface) ResumePlexFilm(ctx context.Context, a frontend.SessionAccess, p frontend.PlexFilm, path string, start int64) (*core.PlaySession, error) {
	b := s.plexFilms()
	if b == nil || a.Protocol != "plex" || a.Owner || a.Viewer == nil || a.Viewer.ID != p.ViewerID || a.Device.ID != p.ClientID || p.Alias == "" {
		return nil, core.ErrUnauthorized
	}
	a.Item = p.Item
	ctx = context.WithValue(ctx, plexOpeningKey{}, plexOpening{p, start})
	if err := b.restoreFilm(filmResource(ctx, path), p.ID, &a, "", "plex"); err != nil {
		return nil, err
	}
	b.mu.Lock()
	live := b.sessions[p.ID]
	if live == nil || live.playRecord.Alias != p.Alias || live.public.Protocol != "plex" {
		b.mu.Unlock()
		return nil, core.ErrNotFound
	}
	source := live.playID
	b.mu.Unlock()
	ps, ok := b.deps.Playback.Session(source)
	if !ok || ps == nil {
		return nil, core.ErrNotFound
	}
	return ps, nil
}

func (s surface) PlexFilmHere(ctx context.Context, id, source string) (bool, bool) {
	b := s.plexFilms()
	if b == nil {
		return false, false
	}
	b.mu.Lock()
	live := b.sessions[id]
	if live == nil || live.public.Protocol != "plex" || live.playRecord.Epoch == 0 {
		b.mu.Unlock()
		return false, false
	}
	p, match := live.playRecord, live.playID == source
	b.mu.Unlock()
	return true, match && b.deps.Plays.Readable(ctx, p)
}
