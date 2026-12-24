package app

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/libraries"
	"github.com/braedonsaunders/ether/internal/livetv/dvr"
	"github.com/braedonsaunders/ether/internal/perftrace"
	"github.com/braedonsaunders/ether/internal/pluginitems"
	"github.com/braedonsaunders/ether/internal/plugins"
	"github.com/braedonsaunders/ether/internal/plugins/adapters"
	"github.com/braedonsaunders/ether/internal/state"
	"github.com/braedonsaunders/ether/internal/viewerpolicy"
)

// Finished Live TV recordings appear as two Ether libraries, Recorded TV
// (show, season, episode) and Recorded Movies, in every app. They are host
// kinds: Ether pushes the items and opens the files itself.
const (
	dvrLibraryPlugin = "ether.dvr"
	dvrTVKind        = "recorded-tv"
	dvrMoviesKind    = "recorded-movies"
)

func dvrKinds() []plugins.MediaKindMeta {
	tv := plugins.MediaKindMeta{
		Key:     dvrTVKind,
		Label:   "Recorded TV",
		Media:   "video",
		Library: plugins.KindLibraryDecl{Name: "Recorded TV", DateDisplay: "date"},
		Fields:  dvrFields(),
		Levels: []plugins.KindLevel{
			{Key: "show", Label: "Show", Role: "show"},
			{Key: "season", Label: "Season"},
			{Key: "episode", Label: "Episode", Role: "episode", Playable: true},
		},
		Present: core.Presentations{
			Plex:         &core.PlexPresentation{Base: "show"},
			MediaBrowser: &core.MediaBrowserPresentation{CollectionType: "tvshows", ItemTypes: map[string]string{"show": "Series", "season": "Season", "episode": "Episode"}},
		},
		Browse: plugins.KindBrowseDecl{Sorts: []string{"title", "added", "released", "index"}, Search: true},
		Sync:   plugins.KindSyncDecl{Mode: plugins.KindSyncPush},
	}
	movies := plugins.MediaKindMeta{
		Key:     dvrMoviesKind,
		Label:   "Recorded Movies",
		Media:   "video",
		Library: plugins.KindLibraryDecl{Name: "Recorded Movies"},
		Fields:  dvrFields(),
		Levels:  []plugins.KindLevel{{Key: "movie", Label: "Movie", Role: "item", Playable: true}},
		Present: core.Presentations{
			Plex:         &core.PlexPresentation{Base: "movie"},
			MediaBrowser: &core.MediaBrowserPresentation{CollectionType: "movies", ItemTypes: map[string]string{"movie": "Movie"}},
		},
		Browse: plugins.KindBrowseDecl{Sorts: []string{"title", "added", "released", "year"}, Search: true},
		Sync:   plugins.KindSyncDecl{Mode: plugins.KindSyncPush},
	}
	return []plugins.MediaKindMeta{tv, movies}
}

func dvrFields() []plugins.KindField {
	return []plugins.KindField{
		{Key: "duration", Type: "duration", Label: "Duration"},
		{Key: "contentRating", Type: "string", Label: "Content rating"},
		{Key: "genres", Type: "strings", Label: "Genres"},
	}
}

func dvrItemFields(ms int64, rating string, genres []string) map[string]json.RawMessage {
	if ms < 1000 && rating == "" && len(genres) == 0 {
		return nil
	}
	fields := make(map[string]json.RawMessage, 3)
	if ms >= 1000 {
		fields["duration"] = json.RawMessage(strconv.FormatInt(ms/1000, 10))
	}
	if rating != "" {
		fields["contentRating"], _ = json.Marshal(rating)
	}
	if len(genres) > 0 {
		fields["genres"], _ = json.Marshal(genres)
	}
	return fields
}

// dvrHints is what an item carries to find its file again.
type dvrHints struct {
	Path        string  `json:"path"`
	DurationSec float64 `json:"durationSec,omitempty"`
	// Genres are this recording's own; the item carries its whole show's.
	Genres []string `json:"genres,omitempty"`
}

type dvrRegFlight struct {
	done chan struct{}
	err  error
}

// dvrLibrary keeps the recordings libraries in step with the DVR store.
type dvrLibrary struct {
	a     *App
	store *dvr.Store
	// items is taken once at build: the sync runs in the background and
	// must not read App fields that tests or shutdown may clear.
	items *pluginitems.Service
	libs  *libraries.Service

	// register creates the libraries; registered records that it succeeded.
	register   func(context.Context) error
	registered bool
	regFlight  *dvrRegFlight

	mu      sync.Mutex
	running bool
	again   bool
}

// recordingGenres is whether the recordings libraries hold the genres of the
// recordings made before they had any. Once true it stays so.
type recordingGenres struct{ settled, waited atomic.Bool }

func (g *recordingGenres) read(ctx context.Context, db *sql.DB) (bool, error) {
	if g.settled.Load() {
		return true, nil
	}
	settled, err := dvr.NewStore(db, nil).GenresSettled(ctx)
	if settled {
		g.settled.Store(true)
	} else {
		g.waited.Store(true)
	}
	return settled, err
}

// recordingGenresUnknown names the recordings' plugin until their genres are
// known: a viewer with a blocked genre sees none of them before.
func (a *App) recordingGenresUnknown(ctx context.Context, kind string) string {
	if kind != "" && kind != dvrTVKind && kind != dvrMoviesKind {
		return ""
	}
	if settled, err := a.recordingGenres.read(ctx, a.db); err == nil && settled {
		return ""
	}
	return dvrLibraryPlugin
}

// buildDVRLibrary keeps the recordings libraries in step with the DVR store.
// The libraries are created with the first recording, not at startup: an
// empty Recorded TV row helps no one, and creating libraries while the
// frontends mount delays them. A server that already has the libraries
// registers them again at startup so their items still resolve.
func (a *App) buildDVRLibrary(ctx context.Context) {
	if a.livetv == nil || a.pluginsRT == nil || a.pluginsRT.kindCatalog == nil || a.pluginsRT.pluginitems == nil {
		return
	}
	kinds := a.pluginsRT.kindCatalog
	root := func() string { return a.liveTVDVRSettings().Dir }
	l := &dvrLibrary{a: a, store: dvr.NewStore(a.db, nil), items: a.pluginsRT.pluginitems, libs: a.libraries}
	l.register = func(ctx context.Context) error {
		for _, k := range dvrKinds() {
			_, err := kinds.RegisterHostKind(ctx, adapters.HostKind{PluginID: dvrLibraryPlugin, Kind: k, Root: root, Resolve: l.resolve, OpenPlacedFile: a.openPlacedRecording})
			if err != nil && !errors.Is(err, libraries.ErrDeleted) {
				return fmt.Errorf("register %s: %w", k.Key, err)
			}
		}
		return nil
	}
	if a.libraries != nil {
		for _, k := range dvrKinds() {
			if _, err := a.libraries.ByPluginKind(ctx, dvrLibraryPlugin, k.Key); err == nil {
				if err := l.registerOnce(ctx); err != nil {
					a.log.Warn("recordings library unavailable", "error", err)
				}
				break
			}
		}
	}
	a.liveDVRLibrary = l
	a.livetv.SetDVRWatched(l.watched(a.state))
	a.livetv.SetDVRRecordingsChanged(l.changed)
	l.changed()
}

// registerOnce creates (or re-registers) the recordings libraries without
// holding l.mu across SQL calls.
func (l *dvrLibrary) registerOnce(ctx context.Context) error {
	for {
		l.mu.Lock()
		if l.registered || l.register == nil {
			l.mu.Unlock()
			return nil
		}
		if f := l.regFlight; f != nil {
			l.mu.Unlock()
			select {
			case <-f.done:
				if f.err == nil {
					return nil
				}
				if ctx.Err() == nil && (errors.Is(f.err, context.Canceled) || errors.Is(f.err, context.DeadlineExceeded)) {
					continue
				}
				return f.err
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		f := &dvrRegFlight{done: make(chan struct{})}
		l.regFlight = f
		fn := l.register
		l.mu.Unlock()

		err := fn(ctx)

		l.mu.Lock()
		if err == nil {
			l.registered = true
		}
		f.err = err
		l.regFlight = nil
		close(f.done)
		l.mu.Unlock()
		return err
	}
}

// changed resyncs in the background; changes during a sync run it again.
func (l *dvrLibrary) changed() {
	l.mu.Lock()
	if l.running {
		l.again = true
		l.mu.Unlock()
		return
	}
	l.running = true
	l.mu.Unlock()
	accepted := l.a.background.Start(func(parent context.Context) {
		parent = perftrace.WithOrigin(parent, "recordings library sync")
		for {
			ctx, cancel := context.WithTimeout(parent, 2*time.Minute)
			more, err := l.sync(ctx)
			cancel()
			if err != nil && parent.Err() == nil {
				l.a.log.Warn("recordings library sync failed", "error", err)
			}
			if !more && !l.a.recordingGenres.settled.Load() {
				// An update is still queueing the recordings it found.
				wait := 2 * time.Second
				if err != nil {
					wait = 30 * time.Second
				}
				select {
				case <-parent.Done():
				case <-time.After(wait):
					more = true
				}
			}
			l.mu.Lock()
			if parent.Err() != nil || !l.again && !more {
				l.running = false
				l.mu.Unlock()
				return
			}
			l.again = false
			l.mu.Unlock()
		}
	})
	if !accepted {
		l.mu.Lock()
		l.running = false
		l.mu.Unlock()
	}
}

func (l *dvrLibrary) sync(ctx context.Context) (bool, error) {
	pending, err := l.store.PendingProjection(ctx)
	if err != nil {
		return false, err
	}
	var projected []dvr.Projection
	var failed error
	for _, change := range pending {
		if failed = l.project(ctx, change); failed != nil {
			break
		}
		projected = append(projected, change)
	}
	if err := l.settleShows(ctx, projected); err != nil {
		return false, errors.Join(failed, err)
	}
	for _, change := range projected {
		if err := l.store.AckProjection(ctx, change); err != nil {
			return false, errors.Join(failed, err)
		}
	}
	more := failed == nil && len(pending) == dvr.ProjectionBatchSize
	if failed == nil && !more && !l.a.recordingGenres.settled.Load() {
		settled, err := l.a.recordingGenres.read(ctx, l.a.db)
		if err == nil && settled && l.a.recordingGenres.waited.Load() {
			// Viewers with a blocked genre see the others again.
			if err = viewerpolicy.Bump(ctx, l.a.db); err == nil {
				l.a.republishPluginShelfPolicies(ctx)
			}
		}
		if err != nil {
			return false, err
		}
	}
	return more, failed
}

// settleShows gives each show these recordings belong to one set of genres:
// all that the guide gave any of its recordings. The show, its seasons and its
// episodes carry the same set, so a viewer's blocked genre hides or shows a
// recorded show as a whole, whichever recording was made first.
func (l *dvrLibrary) settleShows(ctx context.Context, changes []dvr.Projection) error {
	seen := map[string]bool{}
	for _, change := range changes {
		if change.Recording.Programme.IsMovie() {
			continue
		}
		showID, _ := dvrShowID(change.Recording.Programme)
		if seen[showID] {
			continue
		}
		seen[showID] = true
		if err := l.settleShow(ctx, showID); err != nil {
			return err
		}
	}
	return nil
}

func (l *dvrLibrary) settleShow(ctx context.Context, showID string) error {
	show, _, err := l.items.GetByExternal(ctx, dvrLibraryPlugin, dvrTVKind, showID)
	if errors.Is(err, core.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	seasons, err := l.children(ctx, showID)
	if err != nil {
		return err
	}
	items := append([]core.KindItem{show}, seasons...)
	var genres []string
	for _, season := range seasons {
		episodes, err := l.children(ctx, season.ID)
		if err != nil {
			return err
		}
		for _, episode := range episodes {
			var h dvrHints
			_ = json.Unmarshal(episode.Hints, &h)
			genres = append(genres, h.Genres...)
		}
		items = append(items, episodes...)
	}
	genres = dvrGenres(genres)
	want, _ := json.Marshal(genres)
	var changed []core.KindItem
	for _, item := range items {
		if slices.Equal(genres, dvrItemGenres(item)) {
			continue
		}
		item.Fields = maps.Clone(item.Fields)
		if len(genres) == 0 {
			delete(item.Fields, "genres")
		} else {
			if item.Fields == nil {
				item.Fields = map[string]json.RawMessage{}
			}
			item.Fields["genres"] = want
		}
		changed = append(changed, item)
	}
	if len(changed) == 0 {
		return nil
	}
	_, err = l.items.UpsertItems(ctx, dvrLibraryPlugin, dvrTVKind, changed)
	return err
}

func (l *dvrLibrary) children(ctx context.Context, parent string) ([]core.KindItem, error) {
	var out []core.KindItem
	for cursor := ""; ; {
		page, err := l.items.Children(ctx, core.NewItemRef(dvrLibraryPlugin, dvrTVKind, parent), cursor, pluginitems.MaxBrowseLimit)
		if err != nil {
			return nil, err
		}
		out = append(out, page.Items...)
		if cursor = page.NextCursor; cursor == "" {
			return out, nil
		}
	}
}

func dvrItemGenres(item core.KindItem) []string {
	var genres []string
	_ = json.Unmarshal(item.Fields["genres"], &genres)
	return genres
}

// dvrGenres is each genre once, whatever its case, in an order of its own.
func dvrGenres(genres []string) []string {
	out := make([]string, 0, len(genres))
	for _, genre := range genres {
		if genre = strings.TrimSpace(genre); genre != "" {
			out = append(out, genre)
		}
	}
	slices.SortFunc(out, func(a, b string) int {
		return cmp.Or(strings.Compare(strings.ToLower(a), strings.ToLower(b)), strings.Compare(a, b))
	})
	return slices.CompactFunc(out, strings.EqualFold)
}

func (l *dvrLibrary) project(ctx context.Context, change dvr.Projection) error {
	r := change.Recording
	kind := dvrTVKind
	if r.Programme.IsMovie() {
		kind = dvrMoviesKind
	}
	// An intentionally deleted library has no items to project. A delete
	// can also arrive before the first recording was projected.
	if l.libs != nil {
		_, err := l.libs.ByPluginKind(ctx, dvrLibraryPlugin, kind)
		switch {
		case errors.Is(err, libraries.ErrDeleted), change.Deleted && errors.Is(err, core.ErrNotFound):
			return nil
		case err != nil && !errors.Is(err, core.ErrNotFound):
			return err
		}
	}
	if err := l.registerOnce(ctx); err != nil {
		return err
	}
	if _, err := l.items.GetKind(ctx, dvrLibraryPlugin, kind); err != nil {
		l.mu.Lock()
		l.registered = false
		l.mu.Unlock()
		return err
	}
	tv, movies := dvrLibraryItems([]dvr.Recording{r})
	items := tv
	if kind == dvrMoviesKind {
		items = movies
	}
	if !change.Deleted {
		if kind == dvrTVKind {
			// settleShows follows. Until then the show keeps what it carries.
			show, _, err := l.items.GetByExternal(ctx, dvrLibraryPlugin, kind, tv[0].ID)
			if err != nil && !errors.Is(err, core.ErrNotFound) {
				return err
			}
			genres, _ := json.Marshal(dvrGenres(append(dvrItemGenres(show), r.Programme.Genres...)))
			for i := range items {
				if string(genres) != "[]" {
					items[i].Fields = maps.Clone(items[i].Fields)
					if items[i].Fields == nil {
						items[i].Fields = map[string]json.RawMessage{}
					}
					items[i].Fields["genres"] = genres
				}
			}
		}
		if _, err := l.items.UpsertItems(ctx, dvrLibraryPlugin, kind, items); err != nil {
			return err
		}
	} else {
		if err := l.items.DeleteItems(ctx, dvrLibraryPlugin, kind, []string{"rec-" + r.ID}); err != nil {
			return err
		}
		if err := l.pruneEmptyParents(ctx, tv); err != nil {
			return err
		}
	}
	if !change.Deleted && kind == dvrTVKind && r.Programme.Episode > 0 && r.Programme.Season <= 0 {
		// Older imports put numbered specials under the airing year.
		legacy := r
		legacy.Programme.Season, legacy.Programme.Episode = 0, 0
		parents, _ := dvrLibraryItems([]dvr.Recording{legacy})
		if err := l.pruneEmptyParents(ctx, parents); err != nil {
			return err
		}
	}
	if kind == dvrTVKind && r.Programme.ShowGUID != "" {
		// Older versions grouped these episodes by title. Remove those
		// parents once their last episode has moved to its GUID-based show.
		r.Programme.ShowGUID = ""
		legacy, _ := dvrLibraryItems([]dvr.Recording{r})
		return l.pruneEmptyParents(ctx, legacy)
	}
	return nil
}

func (l *dvrLibrary) pruneEmptyParents(ctx context.Context, tv []core.KindItem) error {
	// Clean up empty seasons and shows, checking for a sibling with an
	// indexed one-child read before deleting each parent.
	for i := len(tv) - 2; i >= 0; i-- {
		id := tv[i].ID
		ref := core.NewItemRef(dvrLibraryPlugin, dvrTVKind, id)
		children, err := l.items.Children(ctx, ref, "", 1)
		if errors.Is(err, core.ErrNotFound) {
			continue
		}
		if err != nil {
			return err
		}
		if len(children.Items) != 0 {
			break
		}
		if err := l.items.DeleteItems(ctx, dvrLibraryPlugin, dvrTVKind, []string{id}); err != nil {
			return err
		}
	}
	return nil
}

func dvrHash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:8])
}

func dvrArt(role, url string) []core.KindArtRef {
	if strings.HasPrefix(url, "https://") || strings.HasPrefix(url, "http://") {
		return []core.KindArtRef{{Role: role, URL: url}}
	}
	return nil
}

func dvrShowID(p dvr.Programme) (id, title string) {
	identity, hasGUID := p.ShowIdentity()
	title = dvr.NameRecording(p).Title
	if hasGUID {
		return "show-guid-" + dvrHash(identity), title
	}
	if title == "Recording" && identity == "" {
		identity = dvr.NormTitle(title) // Preserve the existing parent for untitled recordings.
	}
	return "show-" + dvrHash(identity), title
}

// dvrLibraryItems maps finished recordings to library items: parents first,
// then their children, as the item store requires.
func dvrLibraryItems(recs []dvr.Recording) (tv, movies []core.KindItem) {
	var shows, seasons, episodes []core.KindItem
	seenShow, seenSeason := map[string]bool{}, map[string]bool{}
	for _, r := range recs {
		if r.Status != dvr.JobCompleted && r.Status != dvr.JobPartial {
			continue
		}
		p := r.Programme
		p.Genres = dvrGenres(p.Genres)
		name := dvr.NameRecording(p)
		hints, _ := json.Marshal(dvrHints{Path: r.Path, DurationSec: float64(r.DurationMS) / 1000, Genres: p.Genres})
		released := p.Start.Unix()
		playable := r.SizeBytes > 0 && r.DurationMS > 0
		if name.Movie {
			title := name.Title
			if title == "" {
				title = "Recording"
			}
			movies = append(movies, core.KindItem{ID: "rec-" + r.ID, Level: "movie", Title: title, Summary: p.Summary, Year: name.Year, Released: released, Playable: playable, Art: dvrArt("poster", p.Thumb), Fields: dvrItemFields(r.DurationMS, p.Rating, p.Genres), Hints: hints})
			continue
		}
		showID, show := dvrShowID(p)
		parentFields := dvrItemFields(0, p.Rating, p.Genres)
		if !seenShow[showID] {
			seenShow[showID] = true
			shows = append(shows, core.KindItem{ID: showID, Level: "show", Title: show, Art: dvrArt("poster", p.Thumb), Fields: parentFields})
		}
		seasonID := fmt.Sprintf("%s-s%d", showID, name.Season)
		if !seenSeason[seasonID] {
			seenSeason[seasonID] = true
			seasons = append(seasons, core.KindItem{ID: seasonID, Level: "season", ParentID: showID, Index: name.Season, Title: fmt.Sprintf("Season %d", name.Season), Fields: parentFields})
		}
		episodes = append(episodes, core.KindItem{ID: "rec-" + r.ID, Level: "episode", ParentID: seasonID, Index: name.Episode, Title: name.DisplayEpisode(), Summary: p.Summary, Year: name.Year, Released: released, Playable: playable, Art: dvrArt("thumb", p.Thumb), Fields: dvrItemFields(r.DurationMS, p.Rating, p.Genres), Hints: hints})
	}
	tv = append(append(shows, seasons...), episodes...)
	return tv, movies
}

// dvrResolve opens a recording's file. The host kind confines it to the
// recordings folder.
func (l *dvrLibrary) resolve(ctx context.Context, item core.KindItem) ([]core.PlayableSource, error) {
	sources, err := dvrResolve(ctx, item)
	if err == nil {
		return sources, nil
	}
	if !l.a.liveTVRemote() {
		// Serving Live TV in place of the dedicated node: a recording that
		// is not on this node's disk was made there.
		if node := l.a.offlineLiveTVNodeName(ctx); node != "" {
			return nil, &core.RecordingNodeOfflineError{Node: node}
		}
		return sources, err
	}
	id, ok := strings.CutPrefix(item.Ref.External(), "rec-")
	if !ok || id == "" {
		return nil, core.ErrSourceUnavailable
	}
	recording, err := l.store.Recording(ctx, id)
	if err != nil || recording.SizeBytes <= 0 || (recording.Status != dvr.JobCompleted && recording.Status != dvr.JobPartial) {
		return nil, core.ErrSourceUnavailable
	}
	return []core.PlayableSource{{
		ID: "recording", Label: "Recording", Pattern: "file", URL: id,
		MIME: "video/mp2t", Size: recording.SizeBytes, DurationSec: float64(recording.DurationMS) / 1000,
	}}, nil
}

func dvrResolve(_ context.Context, item core.KindItem) ([]core.PlayableSource, error) {
	var h dvrHints
	if err := json.Unmarshal(item.Hints, &h); err != nil || h.Path == "" {
		return nil, core.ErrSourceUnavailable
	}
	info, err := os.Stat(h.Path)
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		return nil, core.ErrSourceUnavailable
	}
	return []core.PlayableSource{{ID: "recording", Label: "Recording", Pattern: "file", Path: h.Path, MIME: "video/mp2t", Size: info.Size(), DurationSec: h.DurationSec}}, nil
}

func (l *dvrLibrary) watched(state *state.State) func(dvr.Recording) (bool, time.Time) {
	return func(r dvr.Recording) (bool, time.Time) {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		kind := dvrTVKind
		if r.Programme.IsMovie() {
			kind = dvrMoviesKind
		}
		item, _, err := l.items.GetByExternal(ctx, dvrLibraryPlugin, kind, "rec-"+r.ID)
		if err != nil || state == nil {
			return false, time.Time{}
		}
		watch, err := state.Get(ctx, r.UserID, item.Key)
		return err == nil && watch.ViewCount > 0, watch.LastViewedAt
	}
}
