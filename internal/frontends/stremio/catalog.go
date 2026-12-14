package stremio

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend"
)

func deviceFor(credential string) frontend.Device {
	h := sha256.Sum256([]byte(credential))
	return frontend.Device{ID: "stremio-" + hex.EncodeToString(h[:16]), Client: "Stremio", Product: "Stremio"}
}

const libraryCatalogPrefix = "ether-lib-"

func libraryCatalogID(viewID string) string { return libraryCatalogPrefix + viewID }

type catalogDescriptor struct {
	typ, id, name, libraryID string
	purpose                  frontend.RowPurpose
	extras                   []string
}

func catalogDescriptors(views []frontend.View) []catalogDescriptor {
	var libraries, catalogs []catalogDescriptor
	types := map[string]bool{}
	for _, view := range views {
		typ := stremioLibraryType(view)
		if typ == "" {
			continue
		}
		types[typ] = true
		libraries = append(libraries, catalogDescriptor{
			typ: typ, id: libraryCatalogID(view.ID), name: view.Name, libraryID: view.ID, extras: []string{"skip"},
		})
	}
	for _, aggregate := range []catalogDescriptor{
		{typ: "movie", id: "ether-movies", name: "Ether Movies"},
		{typ: "series", id: "ether-series", name: "Ether Series"},
	} {
		if !types[aggregate.typ] {
			continue
		}
		aggregate.extras = []string{"search", "skip", "genre"}
		catalogs = append(catalogs, aggregate)
		for _, home := range []catalogDescriptor{
			{id: "ether-continue", name: "Continue Watching", purpose: frontend.RowContinue},
			{id: "ether-recent", name: "Recently Released", purpose: frontend.RowRecentlyReleased},
			{id: "ether-recommendations", name: "Recommendations", purpose: frontend.RowRecommendation},
		} {
			home.typ, home.extras = aggregate.typ, []string{"skip"}
			catalogs = append(catalogs, home)
		}
	}
	return append(catalogs, libraries...)
}

// stremioLibraryType maps a published library's Stremio presentation to a type
// Stremio accepts. Empty means the library has no honest Stremio presentation
// and is not listed (for example a books library).
func stremioLibraryType(view frontend.View) string {
	if view.Native != "" {
		switch view.Native {
		case "movie", "series", "channel", "tv":
			return view.Native
		}
		return ""
	}
	// Native is empty for a view synthesised without a protocol presentation;
	// fall back to the projected media type only when it maps cleanly.
	switch view.Type {
	case "movie":
		return "movie"
	case "show":
		return "series"
	default:
		return ""
	}
}

// stremioMetaID is the Stremio id for a catalog row: tmdb:<id> for a catalogue
// title with a TMDB ID, ether:<key> for a provider-only title, or the plugin
// item's pk: ItemRef. An unaddressable row is omitted.
func stremioMetaID(title frontend.Title, ref frontend.ItemRef) string {
	if title.IDs.TMDB > 0 && !title.Key.Allocated() {
		return "tmdb:" + strconv.FormatInt(title.IDs.TMDB, 10)
	}
	if ref != "" {
		return string(ref)
	}
	if title.Key.Valid() && (title.Key.Kind() == frontend.KindMovie || title.Key.Kind() == frontend.KindShow) {
		return catalogKeyPrefix + title.Key.String()
	}
	return ""
}

// itemRefs maps each plugin-keyed title to its ItemRef through the optional
// frontend.KindRefKeys seam. Catalogue titles never need one.
func (i *instance) itemRefs(r *http.Request, viewer *frontend.Viewer, titles []frontend.Title) (map[frontend.RatingKey]frontend.ItemRef, error) {
	refs, ok := i.host.KindStreams.(frontend.KindRefKeys)
	if !ok || viewer == nil {
		return nil, nil
	}
	keys := make([]frontend.RatingKey, 0, len(titles))
	for _, title := range titles {
		if (title.IDs.TMDB <= 0 || title.Key.Allocated()) && title.Key.IsPluginKey() {
			keys = append(keys, title.Key)
		}
	}
	return pluginItemRefs(r.Context(), viewer, refs, keys)
}

func (i *instance) catalog(w http.ResponseWriter, r *http.Request) {
	credential := r.PathValue("credential")
	viewer, err := i.host.Identity.Resolve(r.Context(), credential)
	if err != nil || viewer == nil {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	i.observeClient(r, credential, viewer)
	typ, id := r.PathValue("type"), r.PathValue("id")
	catalogID := strings.TrimSuffix(id, ".json")
	collectionKey := collectionKeyFromCatalog(catalogID)
	views, viewErr := i.host.Experience.Views(r.Context(), viewer)
	if viewErr != nil {
		http.Error(w, "Unavailable", http.StatusServiceUnavailable)
		return
	}
	descriptors := catalogDescriptors(views)
	var selected catalogDescriptor
	allowed := false
	for _, descriptor := range descriptors {
		if descriptor.typ != typ {
			continue
		}
		if descriptor.id == catalogID {
			selected, allowed = descriptor, true
			break
		}
		if collectionKey != 0 && (typ == "movie" || typ == "series") {
			allowed = true
		}
	}
	purpose, libID := selected.purpose, selected.libraryID
	if !allowed {
		http.NotFound(w, r)
		return
	}
	extra := r.URL.Query()
	if r.PathValue("extra") != "" {
		parts := strings.SplitN(strings.Trim(r.URL.EscapedPath(), "/"), "/", 5)
		if len(parts) != 5 || strings.Contains(parts[4], "/") || !strings.HasSuffix(strings.TrimSuffix(r.PathValue("extra"), "/"), ".json") {
			http.NotFound(w, r)
			return
		}
		// Parse the escaped query segment, including literal punctuation in values.
		raw := parts[4]
		// Drop the five decoded suffix bytes without decoding any value.
		for range ".json" {
			if len(raw) >= 3 && raw[len(raw)-3] == '%' {
				raw = raw[:len(raw)-3]
			} else {
				raw = raw[:len(raw)-1]
			}
		}
		extra, err = url.ParseQuery(raw)
		if err != nil {
			http.Error(w, "Bad Request", http.StatusBadRequest)
			return
		}
	} else if !strings.HasSuffix(id, ".json") {
		http.NotFound(w, r)
		return
	}
	q := frontend.ItemQuery{Limit: catalogWindow, NoTotal: true}
	if skip := extra.Get("skip"); skip != "" {
		q.Offset, err = strconv.Atoi(skip)
		if err != nil || q.Offset < 0 || q.Offset > maxCatalogSkip {
			http.Error(w, "Bad Request", http.StatusBadRequest)
			return
		}
	}
	if genre := extra.Get("genre"); genre != "" {
		q.Filter.Genres = []string{genre}
	}
	device := deviceFor(credential)
	key := catalogQueryKey{viewerID: viewer.ID, deviceID: device.ID, typ: typ, id: catalogID,
		skip: q.Offset, genre: extra.Get("genre"), search: extra.Get("search")}
	var fresh frontend.PageFreshness
	if i.host.PageFreshness != nil {
		fresh = i.host.PageFreshness()
	}
	if collectionKey == 0 {
		if page, ok := i.cachedCatalog(key, fresh); ok {
			i.renderCatalog(w, r, credential, viewer, device, typ, page)
			return
		}
	}
	var titles []frontend.Title
	var cards []catalogCard
	var impressions []frontend.NeutralImpression
	if purpose == frontend.RowRecentlyReleased {
		q.Sort, q.Desc = core.SortReleased, true
		cards, err = i.libraryPage(r, viewer, device, typ, descriptors, q)
	} else if purpose != "" {
		cards, impressions, err = i.homePage(r, viewer, device, typ, purpose, q)
	} else if collectionKey != 0 {
		q.Types = []frontend.MediaType{collectionMediaType(typ)}
		page, e := i.host.Experience.Children(r.Context(), viewer, device, collectionKey, q)
		if errors.Is(e, frontend.ErrNotFound) || errors.Is(e, frontend.ErrUnauthorized) {
			http.NotFound(w, r)
			return
		}
		err, titles = e, page.Items
	} else if query := extra.Get("search"); query != "" {
		scopedLib := libID != "" && (typ == "tv" || typ == "channel")
		if libID != "" && !scopedLib {
			if sr, ok := i.host.Experience.(frontend.LibraryScopeReader); ok {
				if _, scoped, se := sr.LibraryBrowseFilter(r.Context(), viewer, libID, frontend.Filter{}); se == nil && scoped {
					scopedLib = true
				}
			}
		}
		if scopedLib {
			q.Filter.Query = query
			page, e := i.host.Experience.LibraryItems(r.Context(), viewer, device, libID, q)
			err, titles = e, page.Items
		} else {
			q.Types = []frontend.MediaType{collectionMediaType(typ)}
			page, e := i.host.Experience.Search(r.Context(), viewer, device, query, q)
			err, titles = e, page.Page.Items
		}
	} else if libID != "" {
		page, e := i.host.Experience.LibraryItems(r.Context(), viewer, device, libID, q)
		err, titles = e, page.Items
	} else {
		cards, err = i.libraryPage(r, viewer, device, typ, descriptors, q)
	}
	if err != nil {
		http.Error(w, "Unavailable", http.StatusServiceUnavailable)
		return
	}
	if titles != nil {
		cards, err = i.catalogCards(r, viewer, titles)
		if err != nil {
			http.Error(w, "Unavailable", http.StatusServiceUnavailable)
			return
		}
	}
	page := catalogPage{cards: cards, impressions: impressions}
	if collectionKey == 0 {
		i.storeCatalog(key, fresh, page)
	}
	i.renderCatalog(w, r, credential, viewer, device, typ, page)
}

func (i *instance) renderCatalog(w http.ResponseWriter, r *http.Request, credential string, viewer *frontend.Viewer, device frontend.Device, typ string, page catalogPage) {
	cards := page.cards
	titles := make([]frontend.Title, 0, len(cards))
	var previewItems []frontend.Title
	for _, card := range cards {
		titles = append(titles, card.title)
		if card.preview {
			previewItems = append(previewItems, card.title)
		}
	}
	posters := i.artwork(r, credential, viewer, device, titles)
	backdrops := i.backdropArtwork(r, credential, viewer, device, previewItems)
	metas := make([]map[string]any, 0, len(cards))
	for _, card := range cards {
		title := card.title
		meta := map[string]any{"id": card.id, "type": typ, "name": title.Title}
		if title.Summary != "" {
			meta["description"] = title.Summary
		}
		if title.Year > 0 {
			meta["releaseInfo"] = strconv.Itoa(title.Year)
		}
		if poster := posters[title.Key]; poster != "" {
			meta["poster"] = poster
		}
		if backdrop := backdrops[title.Key]; backdrop != "" {
			meta["poster"] = backdrop
			meta["posterShape"] = "landscape"
		}
		metas = append(metas, meta)
	}
	writeJSON(w, map[string]any{"metas": metas})
	if recorder, ok := i.host.Experience.(frontend.DeliveredRowRecorder); ok && len(page.impressions) != 0 {
		recorder.RecordDeliveredRows(viewer, page.impressions)
	}
}

type catalogCard struct {
	id      string
	title   frontend.Title
	preview bool
}

func (i *instance) catalogCards(r *http.Request, viewer *frontend.Viewer, titles []frontend.Title) ([]catalogCard, error) {
	refs, err := i.itemRefs(r, viewer, titles)
	cards := make([]catalogCard, 0, len(titles))
	for _, title := range titles {
		if id := stremioMetaID(title, refs[title.Key]); id != "" {
			cards = append(cards, catalogCard{id: id, title: frontend.Title{
				Key: title.Key, Type: title.Type, Title: title.Title, Summary: title.Summary, Year: title.Year,
				PosterPath: title.PosterPath, BackdropPath: title.BackdropPath,
				Released: title.Released, StoredReleaseTimestamp: title.StoredReleaseTimestamp, ItemRef: title.ItemRef,
			}})
		}
	}
	return cards, err
}

// Each collector serves a single presentation type, so its IDs are unique
// within that type. Skipped cards still participate in deduplication.
type catalogCollector struct {
	seen  map[string]bool
	skip  int
	limit int
	cards []catalogCard
}

func newCatalogCollector(q frontend.ItemQuery) catalogCollector {
	return catalogCollector{seen: make(map[string]bool), skip: q.Offset, limit: q.Limit}
}

func (c *catalogCollector) add(card catalogCard) bool {
	if c.seen[card.id] {
		return false
	}
	c.seen[card.id] = true
	if len(c.seen) <= c.skip {
		return false
	}
	c.cards = append(c.cards, card)
	return true
}

func (c *catalogCollector) full() bool { return len(c.cards) == c.limit }

const (
	catalogWindow  = 100
	maxCatalogSkip = 10000
	// Allow room for nonmatching and duplicate cards while bounding each
	// source independently of the size of its library or Home row.
	maxCatalogCandidates = 4 * (maxCatalogSkip + catalogWindow)
)

type libraryCursor struct {
	id     string
	offset int
	cards  []catalogCard
	done   bool
}

func (i *instance) libraryPage(r *http.Request, viewer *frontend.Viewer, device frontend.Device, typ string, descriptors []catalogDescriptor, q frontend.ItemQuery) ([]catalogCard, error) {
	var cursors []libraryCursor
	for _, descriptor := range descriptors {
		if descriptor.typ == typ && descriptor.libraryID != "" {
			cursors = append(cursors, libraryCursor{id: descriptor.libraryID})
		}
	}
	// Generic catalogues retain library order. Release pages merge the heads
	// of sorted windows, advancing only the source whose head is consumed.
	recent := q.Sort == core.SortReleased
	query := q
	query.NoTotal, query.SuppressExpand = true, true
	ctx := frontend.WithStoredArtwork(r.Context())
	collector := newCatalogCollector(q)
	for prefix := 0; !collector.full(); {
		best := -1
		for n := prefix; n < len(cursors); n++ {
			cursor := &cursors[n]
			for len(cursor.cards) == 0 && !cursor.done && cursor.offset < maxCatalogCandidates {
				query.Offset = cursor.offset
				query.Limit = min(catalogWindow, maxCatalogCandidates-cursor.offset)
				page, err := i.host.Experience.LibraryItems(ctx, viewer, device, cursor.id, query)
				if err != nil {
					return nil, err
				}
				cursor.offset += len(page.Items)
				cursor.done = len(page.Items) < query.Limit || page.TotalExact && cursor.offset >= page.Total
				cursor.cards, err = i.catalogCards(r, viewer, page.Items)
				if err != nil {
					return nil, err
				}
			}
			if len(cursor.cards) == 0 {
				if !cursor.done {
					return collector.cards, nil
				}
				continue
			}
			if !recent {
				prefix, best = n, n
				break
			}
			if best < 0 || core.CompareTitleRelease(cursor.cards[0].title, cursors[best].cards[0].title, true) < 0 {
				best = n
			}
		}
		if best < 0 {
			break
		}
		cursor := &cursors[best]
		collector.add(cursor.cards[0])
		cursor.cards = cursor.cards[1:]
	}
	return collector.cards, nil
}

func (i *instance) homePage(r *http.Request, viewer *frontend.Viewer, device frontend.Device, typ string, purpose frontend.RowPurpose, q frontend.ItemQuery) ([]catalogCard, []frontend.NeutralImpression, error) {
	req := frontend.RowRequest{Viewer: viewer, Device: device, Placement: frontend.PlacementHome, Purpose: purpose, Limit: catalogWindow}
	if purpose == frontend.RowRecommendation {
		req.Purpose = ""
	}
	previousSize := make(map[string]int)
	for {
		rows, err := i.homeRows(r.Context(), req)
		if err != nil {
			return nil, nil, err
		}
		collector := newCatalogCollector(q)
		var impressions []frontend.NeutralImpression
		expand := false
		rank := 0
		for _, row := range rows {
			if !catalogRow(purpose, row) {
				continue
			}
			items := row.Items[:min(len(row.Items), req.Limit)]
			size := len(items)
			if len(row.Entries) > 0 {
				size = min(len(row.Entries), req.Limit)
				items = nil
				for _, entry := range row.Entries[:size] {
					if entry.Kind == frontend.RowEntryTitle && entry.Title != nil {
						items = append(items, *entry.Title)
					}
				}
			}
			impression := frontend.NeutralImpression{RowID: row.ID, Kind: row.Kind,
				Title: row.Title, Purpose: row.Purpose, Rank: rank, Situation: row.Situation}
			rank++
			for start := 0; start < len(items) && !collector.full(); start += catalogWindow {
				window := items[start:min(start+catalogWindow, len(items))]
				if typ == "series" {
					window, err = i.seriesCards(r, viewer, device, window)
					if err != nil {
						return nil, nil, err
					}
				}
				var matching []frontend.Title
				for _, title := range window {
					if title.Type == collectionMediaType(typ) {
						matching = append(matching, title)
					}
				}
				cards, err := i.catalogCards(r, viewer, matching)
				if err != nil {
					return nil, nil, err
				}
				for _, card := range cards {
					card.preview = row.PreviewOnFocus
					if collector.add(card) {
						impression.Items = append(impression.Items, card.title.Key)
					}
					if collector.full() {
						break
					}
				}
			}
			if len(impression.Items) != 0 {
				impressions = append(impressions, impression)
			}
			if collector.full() {
				break
			}
			// A full prefix may have more even if the producer omitted More.
			// Some rows have a producer-side cap and cannot grow when asked.
			rowKey := row.Key
			if rowKey == "" {
				rowKey = row.ID
			}
			if previous, tried := previousSize[rowKey]; req.Limit < maxCatalogCandidates &&
				(row.More || size == req.Limit) && (!tried || size > previous) {
				previousSize[rowKey] = size
				expand = true
				break
			}
		}
		if !expand {
			return collector.cards, impressions, nil
		}
		req.Limit = min(req.Limit*2, maxCatalogCandidates)
	}
}

// catalogRow reports whether a Home row feeds the catalogue for purpose.
// Continue Watching reads the Continue row. Recommendations reads every
// watch row on the Home page except the ones other catalogues or apps
// own (Continue, Next Up, Live, listening rows) and plugin surfaces.
func catalogRow(purpose frontend.RowPurpose, row frontend.Row) bool {
	if purpose != frontend.RowRecommendation {
		return row.Purpose == purpose
	}
	if row.Layout.Present.Surface != nil {
		return false
	}
	if experience := row.Layout.Present.Experience; experience != "" && experience != "watch" {
		return false
	}
	switch row.Purpose {
	case frontend.RowContinue, frontend.RowNextUp, frontend.RowLive, frontend.RowRecentContexts, frontend.RowLiked:
		return false
	}
	return true
}

type rowSnapshot interface {
	SnapshotRows(context.Context, frontend.RowRequest) ([]frontend.Row, error)
}

func (i *instance) homeRows(ctx context.Context, req frontend.RowRequest) ([]frontend.Row, error) {
	if snap, ok := i.host.Experience.(rowSnapshot); ok {
		return snap.SnapshotRows(ctx, req)
	}
	return i.host.Experience.Rows(ctx, req)
}

func (i *instance) seriesCards(r *http.Request, viewer *frontend.Viewer, device frontend.Device, items []frontend.Title) ([]frontend.Title, error) {
	var need []frontend.RatingKey
	requested := make(map[frontend.RatingKey]bool)
	for _, title := range items {
		if title.Type == "episode" && title.ShowKey != 0 &&
			(title.ShowTitle == "" || title.ShowYear == 0 || title.ShowIDs.TMDB <= 0) && !requested[title.ShowKey] {
			need = append(need, title.ShowKey)
			requested[title.ShowKey] = true
		}
	}
	parents := make(map[frontend.RatingKey]frontend.Title, len(need))
	if len(need) != 0 {
		ctx := frontend.WithNoContainerExpand(r.Context())
		if batch, ok := i.host.Experience.(frontend.TitleBatchReader); ok {
			shows, err := batch.BatchTitles(ctx, viewer, need)
			if err != nil {
				return nil, err
			}
			for _, show := range shows {
				parents[show.Key] = show
			}
		} else {
			for _, key := range need {
				detail, err := i.host.Experience.Item(ctx, frontend.ItemRequest{Viewer: viewer, Device: device, Key: key})
				if err == nil {
					parents[key] = detail.Title
				}
			}
		}
	}
	out := make([]frontend.Title, 0, len(items))
	for _, title := range items {
		if title.Type != "episode" || title.ShowKey == 0 {
			out = append(out, title)
			continue
		}
		show := parents[title.ShowKey]
		if show.Type != frontend.TypeShow {
			show = frontend.Title{Key: title.ShowKey, Type: frontend.TypeShow}
		}
		if show.IDs.TMDB == 0 {
			show.IDs.TMDB = title.ShowIDs.TMDB
		}
		if show.Title == "" {
			show.Title = title.ShowTitle
		}
		if show.Year == 0 {
			show.Year = title.ShowYear
		}
		if show.Title != "" {
			out = append(out, show)
		}
	}
	return out, nil
}

type catalogQueryKey struct {
	viewerID                         int64
	deviceID, typ, id, genre, search string
	skip                             int
}

func (i *instance) cachedCatalog(key catalogQueryKey, fresh frontend.PageFreshness) (catalogPage, bool) {
	if i.host.PageFreshness == nil {
		return catalogPage{}, false
	}
	i.pages.mu.Lock()
	defer i.pages.mu.Unlock()
	ent, ok := i.pages.entries[key]
	if !ok || ent.fresh != fresh || time.Since(ent.at) >= catalogPageTTL {
		if ok {
			delete(i.pages.entries, key)
		}
		return catalogPage{}, false
	}
	return ent, true
}

func (i *instance) storeCatalog(key catalogQueryKey, fresh frontend.PageFreshness, page catalogPage) {
	if i.host.PageFreshness == nil {
		return
	}
	now := time.Now()
	i.pages.mu.Lock()
	defer i.pages.mu.Unlock()
	if i.pages.entries == nil {
		i.pages.entries = map[catalogQueryKey]catalogPage{}
	}
	if len(i.pages.entries) >= 128 {
		for k, ent := range i.pages.entries {
			if now.Sub(ent.at) >= catalogPageTTL {
				delete(i.pages.entries, k)
			}
		}
		if len(i.pages.entries) >= 128 {
			i.pages.entries = map[catalogQueryKey]catalogPage{}
		}
	}
	page.fresh, page.at = fresh, now
	i.pages.entries[key] = page
}
