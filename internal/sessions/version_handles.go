package sessions

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"strings"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/partids"
	"github.com/braedonsaunders/ether/internal/store"
)

func init() {
	// Version ids are derived from (surface, title, release) with a keyed
	// hash, so one row per pair serves every viewer and device: no
	// per-viewer handle rows and no admission cap. The per-viewer table
	// and its capability headers go.
	store.RegisterAfter("sessions_version_ids", "sessions", "capability_headers")
	store.Register("sessions_version_ids", 1, `CREATE TABLE sessions_version_ids (
		handle TEXT PRIMARY KEY,
		surface TEXT NOT NULL,
		item_id BIGINT NOT NULL,
		release_id TEXT NOT NULL,
		seen_at BIGINT NOT NULL
	);
	CREATE INDEX sessions_version_ids_seen ON sessions_version_ids(seen_at);
	DROP TABLE sessions_version_handles;
	DELETE FROM capability_headers WHERE namespace='sessions.version';`)
}

type versionHandles struct {
	db       *sql.DB // read-only compatibility for handles issued by older nodes
	broker   *Broker
	protocol frontend.Protocol
	key      []byte
}

// NewVersionHandles creates a surface's version identifiers. The key is
// shared across nodes. A handle identifies a selection but grants no access.
func NewVersionHandles(db *sql.DB, b *Broker, protocol frontend.Protocol, key []byte) (frontend.VersionHandles, error) {
	if b == nil || protocol == "" || len(key) < 16 {
		return nil, errors.New("sessions: missing version handle dependency")
	}
	if len(b.deps.VersionIDKey) == 0 {
		b.mu.Lock()
		if len(b.versionKey) == 0 {
			b.versionKey = append([]byte(nil), key...)
		}
		b.mu.Unlock()
	}
	return &versionHandles{db: db, broker: b, protocol: protocol, key: append([]byte(nil), key...)}, nil
}

func (b *Broker) versionHandles(protocol frontend.Protocol) *versionHandles {
	key := b.deps.VersionIDKey
	if len(key) == 0 {
		b.mu.Lock()
		key = b.versionKey
		b.mu.Unlock()
	}
	return &versionHandles{db: b.deps.DB, broker: b, protocol: protocol, key: key}
}

func (v *versionHandles) allowedOffers(ctx context.Context, scope frontend.VersionScope, item core.RatingKey) (*core.Viewer, map[string]bool, error) {
	return v.versionOffers(ctx, scope, item, frontend.QuietIdentity(ctx))
}

func (v *versionHandles) versionOffers(ctx context.Context, scope frontend.VersionScope, item core.RatingKey, preview bool) (*core.Viewer, map[string]bool, error) {
	if scope.Protocol != v.protocol || scope.Device.ID == "" || len(scope.Device.ID) > 512 || item == 0 {
		return nil, nil, core.ErrNotFound
	}
	viewer, err := v.broker.viewer(ctx, scope.Viewer)
	if err != nil {
		return nil, nil, err
	}
	caps := scope.Caps
	caps.Protocol = v.protocol
	caps.ClientID = clientKey(v.protocol, scope.Device)
	confirm := v.broker.confirm
	if preview {
		confirm = func(ctx context.Context, viewer *core.Viewer, caps core.ClientCaps) (*core.Viewer, error) {
			return v.broker.confirmPreview(ctx, viewer, caps, true)
		}
	}
	viewer, err = confirm(ctx, viewer, caps)
	if err != nil {
		return nil, nil, err
	}
	if caps.Remote && v.broker.deps.RemoteBitrateLimit != nil {
		if limit := v.broker.deps.RemoteBitrateLimit(); limit > 0 && (caps.MaxBitrateKbps == 0 || limit < caps.MaxBitrateKbps) {
			caps.MaxBitrateKbps = limit
		}
	}
	if limit := v.broker.deps.BitrateLimit(viewer); limit > 0 && (caps.MaxBitrateKbps == 0 || limit < caps.MaxBitrateKbps) {
		caps.MaxBitrateKbps = limit
	}
	// A plugin or personal local kind item's version menu comes from its own
	// sources, not the catalogue release pipeline.
	if v.broker.isKindKey(item) {
		if v.broker.deps.KindVersions == nil {
			return nil, nil, core.ErrNotFound
		}
		offered, err := v.broker.deps.KindVersions(core.WithLiveApp(ctx, string(scope.Protocol)), viewer, item)
		if err != nil {
			return nil, nil, err
		}
		allowed := make(map[string]bool, len(offered)*2)
		for _, candidate := range offered {
			if candidate.ID != "" {
				allowed[candidate.ID] = true
			}
			if candidate.Release.ID != "" {
				allowed[candidate.Release.ID] = true
			}
		}
		v.addActiveOffers(viewer.ID, scope.Device.ID, item, allowed)
		return viewer, allowed, nil
	}
	if v.broker.deps.Variants == nil {
		return nil, nil, core.ErrNotFound
	}
	title, err := v.broker.deps.Lookup(core.WithLiveApp(ctx, string(scope.Protocol)), viewer, scope.Device, item)
	if err != nil || title == nil || title.Key != item || v.broker.titleUnreleased(ctx, title) {
		return nil, nil, core.ErrNotFound
	}
	if title.Type == core.TypeShow || title.Type == core.TypeSeason {
		return nil, nil, core.ErrNotFound
	}
	offered, err := v.broker.deps.Variants(ctx, viewer, title, caps)
	allowed := make(map[string]bool, len(offered))
	v.addActiveOffers(viewer.ID, scope.Device.ID, item, allowed)
	if err != nil && len(allowed) == 0 {
		return nil, nil, err
	}
	for _, candidate := range offered {
		allowed[candidate.ID] = true
		if candidate.Auto && (candidate.Release.GrantedLocalFile() ||
			v.broker.deps.VersionDiscoveryOnPlay != nil && v.broker.deps.VersionDiscoveryOnPlay(ctx, v.protocol, viewer, title)) {
			// A previously opened menu may still hold More versions after a
			// search snapshot replaces the placeholder with concrete offers.
			allowed[core.MoreVersionsSelector] = true
		}
		if id := candidate.Release.ID; id != "" && !core.IsAutoVersionSelector(id) && !core.IsExplicitVersionSlotSelector(id) {
			allowed[id] = true
		}
	}
	return viewer, allowed, nil
}

func (v *versionHandles) addActiveOffers(viewer int64, device string, item core.RatingKey, allowed map[string]bool) {
	b := v.broker
	b.mu.Lock()
	for _, p := range b.plans {
		if p.request.Viewer != nil && p.request.Viewer.ID == viewer && p.request.Protocol == v.protocol && p.request.Device.ID == device && p.request.Item == item &&
			p.source != nil && p.source.Resolution != nil {
			allowed[p.source.Resolution.Release.ID] = true
		}
	}
	var playIDs []string
	for _, s := range b.sessions {
		if s != nil && s.public.ViewerID == viewer && s.public.Protocol == v.protocol && s.public.Device.ID == device && s.public.Item == item {
			playIDs = append(playIDs, s.playID)
		}
	}
	b.mu.Unlock()
	for _, id := range playIDs {
		if ps, ok := b.deps.Playback.Session(id); ok && ps != nil && ps.Resolution != nil {
			allowed[ps.Resolution.Release.ID] = true
		}
	}
}

func (v *versionHandles) IssueProjectedVersions(_ context.Context, scope frontend.VersionScope, item core.RatingKey, releases []string) (map[string]string, error) {
	if scope.Protocol != v.protocol || scope.Viewer == nil || scope.Device.ID == "" || len(scope.Device.ID) > 512 || item == 0 || len(releases) == 0 || len(releases) > 128 {
		return nil, core.ErrNotFound
	}
	out := make(map[string]string, len(releases))
	for _, release := range releases {
		if release == "" || len(release) > 512 {
			return nil, core.ErrNotFound
		}
		out[release] = versionID(v.key, v.protocol, item, release)
	}
	return out, nil
}

func (v *versionHandles) IssueBatch(ctx context.Context, scope frontend.VersionScope, item core.RatingKey, releases []string) (map[string]string, error) {
	return v.versionHandles(ctx, scope, item, releases, frontend.QuietIdentity(ctx))
}

func (v *versionHandles) PreviewVersionHandles(ctx context.Context, scope frontend.VersionScope, item core.RatingKey, releases []string) (map[string]string, error) {
	return v.versionHandles(ctx, scope, item, releases, true)
}

func (v *versionHandles) versionHandles(ctx context.Context, scope frontend.VersionScope, item core.RatingKey, releases []string, preview bool) (map[string]string, error) {
	if len(releases) == 0 || len(releases) > 128 {
		return nil, core.ErrNotAvailable
	}
	_, offered, err := v.versionOffers(ctx, scope, item, preview)
	if err != nil {
		return nil, err
	}
	for _, release := range releases {
		if release == "" || len(release) > 512 || !offered[release] {
			return nil, core.ErrNotFound
		}
	}
	out := make(map[string]string, len(releases))
	for _, release := range releases {
		out[release] = versionID(v.key, v.protocol, item, release)
	}
	return out, nil
}

func (v *versionHandles) Issue(ctx context.Context, scope frontend.VersionScope, item core.RatingKey, release string) (string, error) {
	handles, err := v.IssueBatch(ctx, scope, item, []string{release})
	if err != nil {
		return "", err
	}
	return handles[release], nil
}

// ListedHandle derives the id Issue would return for (item, release) on this
// surface, with no offer check and no write: list rows name configured
// version slots this way. The id grants nothing; ResolveListed checks the
// offer when it is played.
func (v *versionHandles) ListedHandle(scope frontend.VersionScope, item core.RatingKey, release string) string {
	if scope.Protocol != v.protocol || item == 0 || release == "" || len(release) > 512 {
		return ""
	}
	return versionID(v.key, v.protocol, item, release)
}

// ResolveListed resolves an id ListedHandle derived for item: it matches the
// id against the projected choice first, then against current offers for
// this item.
func (v *versionHandles) ResolveListed(ctx context.Context, scope frontend.VersionScope, item core.RatingKey, handle string) (frontend.VersionTarget, error) {
	handle = normalizeVersionHandle(handle)
	if handle == "" {
		return frontend.VersionTarget{}, core.ErrNotFound
	}
	if scope.Viewer != nil && !v.broker.isKindKey(item) {
		shown := v.broker.shownVersionOffer(v.protocol, scope.Viewer.ID, scope.Device.ID, handle)
		for _, selector := range []string{core.ExactVersionRelease(shown.ID, shown), shown.ID} {
			if selector == "" || versionID(v.key, v.protocol, item, selector) != handle {
				continue
			}
			if _, _, err := v.authorizeVersionParent(ctx, scope, item); err != nil {
				return frontend.VersionTarget{}, err
			}
			return frontend.VersionTarget{Item: item, Release: selector}, nil
		}
		// A different node can reconstruct the same configured menu without
		// relying on another node's memories or a live release listing.
		if project := v.broker.deps.ProjectVersionSlots; project != nil {
			viewer, title, err := v.authorizeVersionParent(ctx, scope, item)
			if err != nil {
				return frontend.VersionTarget{}, err
			}
			caps := scope.Caps
			projectCtx := ctx
			if v.protocol == "vela" {
				projectCtx = core.WithLocalResponse(core.WithColdDetail(ctx, item))
			} else {
				caps.MaxBitrateKbps, caps.DefaultRemoteBitrate = 0, false
			}
			if versions, err := project(projectCtx, core.ResolveRequest{Title: title, Client: caps, User: viewer}, core.MaxVariants, v.protocol == "vela"); err == nil {
				for _, slot := range versions {
					if slot.Auto && v.protocol != "vela" {
						continue
					}
					for _, selector := range []string{core.ExactVersionRelease(slot.ID, slot), slot.ID} {
						if selector != "" && len(selector) <= 512 && versionID(v.key, v.protocol, item, selector) == handle {
							v.RememberVersionOffer(scope, handle, slot)
							return frontend.VersionTarget{Item: item, Release: selector}, nil
						}
					}
				}
			}
		}
	}
	_, offered, err := v.allowedOffers(ctx, scope, item)
	if err != nil {
		return frontend.VersionTarget{}, err
	}
	for release := range offered {
		if release == "" || len(release) > 512 || versionID(v.key, v.protocol, item, release) != handle {
			continue
		}
		return frontend.VersionTarget{Item: item, Release: release}, nil
	}
	return frontend.VersionTarget{}, core.ErrNotFound
}

// resolveItemVersion resolves a handle within the title already authorized by
// the playback request. Stored-only callers revalidate source policy on open.
func (v *versionHandles) resolveItemVersion(ctx context.Context, scope frontend.VersionScope, item core.RatingKey, handle string, storedOnly bool) (core.RatingKey, string, error) {
	if storedOnly {
		return v.lookupRow(ctx, scope, handle)
	}
	parent, release, err := v.resolveRecord(ctx, scope, handle)
	if v.protocol == "vela" && errors.Is(err, core.ErrNotFound) {
		target, listedErr := v.ResolveListed(ctx, scope, item, handle)
		return target.Item, target.Release, listedErr
	}
	return parent, release, err
}

// verifyResolvedVersion authenticates a release already resolved by the
// frontend. A compact handle can be checked directly with that selector even
// if the menu changed between resolution and the playback request.
func (v *versionHandles) verifyResolvedVersion(ctx context.Context, scope frontend.VersionScope, item core.RatingKey, handle, release string) error {
	if scope.Protocol != v.protocol || scope.Viewer == nil || scope.Device.ID == "" || len(scope.Device.ID) > 512 {
		return core.ErrNotFound
	}
	handle = normalizeVersionHandle(handle)
	if len(v.key) >= 16 && handle != "" && handle == versionID(v.key, v.protocol, item, release) {
		return nil
	}
	if len(handle) == 36 && handle == legacyVersionID(v.key, v.protocol, item, release) {
		parent, selector, _, err := v.lookupLegacyVersion(ctx, handle)
		if err == nil && parent == item && selector == release {
			return nil
		}
		if err != nil && !errors.Is(err, core.ErrNotFound) {
			return err
		}
	}
	return core.ErrNotFound
}

func (v *versionHandles) ResolveListedPrefix(ctx context.Context, scope frontend.VersionScope, item core.RatingKey, prefix string) (string, frontend.VersionTarget, error) {
	if len(prefix) != 8 || scope.Protocol != "jellyfin" || !item.IsLocalFileKey() || !frontend.InfuseJellyfin(scope.Device.Client) {
		return "", frontend.VersionTarget{}, core.ErrNotFound
	}
	if _, err := hex.DecodeString(prefix); err != nil {
		return "", frontend.VersionTarget{}, core.ErrNotFound
	}
	_, offered, err := v.allowedOffers(ctx, scope, item)
	if err != nil {
		return "", frontend.VersionTarget{}, err
	}
	var match, selected string
	for release := range offered {
		handle := v.ListedHandle(scope, item, release)
		if len(handle) < len(prefix) || !strings.EqualFold(handle[:len(prefix)], prefix) {
			continue
		}
		if match != "" {
			return "", frontend.VersionTarget{}, core.ErrNotFound
		}
		match, selected = handle, release
	}
	if match == "" {
		return "", frontend.VersionTarget{}, core.ErrNotFound
	}
	return match, frontend.VersionTarget{Item: item, Release: selected}, nil
}

func (v *versionHandles) Resolve(ctx context.Context, scope frontend.VersionScope, handle string) (frontend.VersionTarget, error) {
	item, release, err := v.resolveRecord(ctx, scope, handle)
	return frontend.VersionTarget{Item: item, Release: release}, err
}

// LookupStoredVersion maps a selection without opening a source. A miss
// means Resolve cannot find the selector either.
func (v *versionHandles) LookupStoredVersion(ctx context.Context, scope frontend.VersionScope, handle string) (frontend.VersionTarget, error) {
	item, release, missing, err := v.lookupStoredRow(frontend.WithQuietIdentity(ctx), scope, handle)
	if missing {
		err = frontend.ErrVersionNotStored
	}
	return frontend.VersionTarget{Item: item, Release: release}, err
}

// ResolveOfflineVersion resolves an issued or listed ID against this title's
// offers without consulting a live session's version substitution.
func (v *versionHandles) ResolveOfflineVersion(ctx context.Context, scope frontend.VersionScope, item core.RatingKey, handle string) (frontend.VersionTarget, error) {
	handle = normalizeVersionHandle(handle)
	if handle == "" {
		return frontend.VersionTarget{}, core.ErrNotFound
	}
	_, offered, err := v.allowedOffers(ctx, scope, item)
	if err != nil {
		return frontend.VersionTarget{}, err
	}
	for release := range offered {
		if versionID(v.key, v.protocol, item, release) == handle {
			return frontend.VersionTarget{Item: item, Release: release}, nil
		}
	}
	return frontend.VersionTarget{}, core.ErrNotFound
}

// ResolveStaleParent identifies the parent item of a previously issued handle
// on this surface whose release is no longer offered, while still verifying
// viewer authorization and item visibility.
func (v *versionHandles) ResolveStaleParent(ctx context.Context, scope frontend.VersionScope, handle string) (core.RatingKey, error) {
	item, _, err := v.lookupRow(ctx, scope, handle)
	if err != nil {
		return 0, err
	}
	if _, _, err := v.authorizeVersionParent(ctx, scope, item); err != nil {
		return 0, err
	}
	return item, nil
}

func (v *versionHandles) authorizeVersionParent(ctx context.Context, scope frontend.VersionScope, item core.RatingKey) (*core.Viewer, *core.Title, error) {
	if scope.Protocol != v.protocol || scope.Device.ID == "" || len(scope.Device.ID) > 512 {
		return nil, nil, core.ErrNotFound
	}
	viewer, err := v.broker.viewer(ctx, scope.Viewer)
	if err != nil {
		return nil, nil, err
	}
	caps := v.broker.playCaps(viewer, v.protocol, scope.Device, scope.Caps)
	if frontend.QuietIdentity(ctx) {
		viewer, err = v.broker.confirmPreview(ctx, viewer, caps, true)
	} else {
		viewer, err = v.broker.confirm(ctx, viewer, caps)
	}
	if err != nil {
		return nil, nil, err
	}
	title, err := v.broker.deps.Lookup(core.WithLiveApp(ctx, string(scope.Protocol)), viewer, scope.Device, item)
	if err != nil || title == nil || title.Key != item || v.broker.titleUnreleased(ctx, title) {
		return nil, nil, core.ErrNotFound
	}
	if title.Type == core.TypeShow || title.Type == core.TypeSeason {
		return nil, nil, core.ErrNotFound
	}
	return viewer, title, nil
}

func (v *versionHandles) resolveRecord(ctx context.Context, scope frontend.VersionScope, handle string) (core.RatingKey, string, error) {
	item, release, err := v.lookupRow(ctx, scope, handle)
	if err != nil {
		return 0, "", err
	}
	_, offered, err := v.versionOffers(ctx, scope, item, frontend.QuietIdentity(ctx))
	if err != nil {
		return 0, "", err
	}
	// A concrete offer from a server-projected menu can be reopened on its
	// issuing device. Source admission still checks policy.
	shown := v.broker.shownVersionOffer(v.protocol, scope.Viewer.ID, scope.Device.ID, normalizeVersionHandle(handle))
	mediaBrowser := v.protocol == "jellyfin" || v.protocol == "emby"
	knownExact := (v.protocol == "vela" || mediaBrowser) && shown.Release.ID == release
	// A configured slot issued before discovery can disappear from the
	// current offer set while the client still holds its handle.
	knownSlot := shown.ID == release && shown.Release.ID == "" &&
		(core.VersionSlotLanguage(release) != "" || release == core.MoreVersionsSelector || mediaBrowser && core.IsExplicitVersionSlotSelector(release))
	if release == "" || len(release) > 512 || (!offered[release] && !knownExact && !knownSlot) {
		return 0, "", core.ErrNotFound
	}

	return item, release, nil
}

// lookupRow identifies a selector. resolveRecord checks current eligibility
// before exposing it as an offered version.
func (v *versionHandles) lookupRow(ctx context.Context, scope frontend.VersionScope, handle string) (core.RatingKey, string, error) {
	item, release, _, err := v.lookupStoredRow(ctx, scope, handle)
	return item, release, err
}

// lookupStoredRow resolves the selector without refreshing any persistent
// state. Only UUIDs issued by older nodes need a reverse lookup row.
func (v *versionHandles) lookupStoredRow(ctx context.Context, scope frontend.VersionScope, handle string) (core.RatingKey, string, bool, error) {
	handle = normalizeVersionHandle(handle)
	if scope.Protocol != v.protocol || scope.Device.ID == "" || len(scope.Device.ID) > 512 || scope.Viewer == nil || handle == "" {
		return 0, "", false, core.ErrNotFound
	}
	if _, err := v.broker.viewer(ctx, scope.Viewer); err != nil {
		return 0, "", false, err
	}
	if strings.HasPrefix(handle, versionTokenPrefix) {
		if item, release := decodeVersionToken(v.key, v.protocol, handle); item != 0 {
			return item, release, false, nil
		}
		return 0, "", false, core.ErrNotFound
	}
	if compactVersionID(v.protocol) && len(v.key) >= 16 {
		if item := compactVersionParent(handle); item != 0 {
			target, err := v.ResolveListed(ctx, scope, item, handle)
			if err == nil {
				return target.Item, target.Release, false, nil
			}
			if !errors.Is(err, core.ErrNotFound) {
				return 0, "", false, err
			}
			if v.db != nil && !v.broker.isKindKey(item) {
				release, err := v.publishedVersion(ctx, scope, item, handle)
				if err != nil && !errors.Is(err, core.ErrNotFound) {
					return 0, "", false, err
				}
				if release != "" {
					return item, release, false, nil
				}
			}
		}
	}
	return v.lookupLegacyVersion(ctx, handle)
}

// A removed or reranked release can still have an existing published Part
// identity. Use its selector to recognize a stale UUID without retaining a
// MediaBrowser mapping. Opening the release still goes through admission.
func (v *versionHandles) publishedVersion(ctx context.Context, scope frontend.VersionScope, item core.RatingKey, handle string) (string, error) {
	if _, _, err := v.authorizeVersionParent(ctx, scope, item); err != nil {
		return "", err
	}
	rows, err := v.db.QueryContext(ctx, `SELECT release_id FROM plex_release_parts WHERE rating_key=?`, item)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	for rows.Next() {
		var release string
		if err := rows.Scan(&release); err != nil {
			return "", err
		}
		for _, selector := range []string{release, partids.ReleaseChoicePrefix + release} {
			if selector != "" && len(selector) <= 512 && versionID(v.key, v.protocol, item, selector) == handle {
				return selector, nil
			}
		}
	}
	return "", rows.Err()
}

func (v *versionHandles) lookupLegacyVersion(ctx context.Context, handle string) (core.RatingKey, string, bool, error) {
	if v.db == nil {
		return 0, "", true, core.ErrNotFound
	}
	var item core.RatingKey
	var release string
	err := v.db.QueryRowContext(ctx, `SELECT item_id,release_id FROM sessions_version_ids WHERE handle=? AND surface=?`, handle, string(v.protocol)).Scan(&item, &release)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, "", true, core.ErrNotFound
	}
	if err != nil {
		return 0, "", false, err
	}
	if len(v.key) < 16 || legacyVersionID(v.key, v.protocol, item, release) != handle {
		return 0, "", false, core.ErrNotFound
	}
	return item, release, false, nil
}

func (v *versionHandles) MatchSession(ctx context.Context, scope frontend.VersionScope, handle, sessionID string) error {
	handle = normalizeVersionHandle(handle)
	if handle == "" || scope.Protocol != v.protocol {
		return core.ErrNotFound
	}
	s, _, err := v.broker.access(ctx, frontend.SessionAccess{Viewer: scope.Viewer, Device: scope.Device, Protocol: scope.Protocol}, sessionID)
	if err != nil {
		return err
	}
	// The plan already authorized this exact handle for the opened source.
	// Rechecking a catalogue offer here would break streams after reranking
	// or failover. Kind playback still revalidates its source-specific offer.
	if s.versionHandle != handle {
		return core.ErrNotFound
	}
	if v.broker.isKindKey(s.public.Item) {
		if item, _, err := v.resolveRecord(ctx, scope, handle); err != nil || item != s.public.Item {
			return core.ErrNotFound
		}
	}
	ps, ok := v.broker.deps.Playback.Session(s.playID)
	// An Auto entry may already have failed over to another release.
	if !ok || ps == nil || ps.Resolution == nil || (ps.Resolution.Release.ID != s.exactRelease && !s.autoRelease) {
		return core.ErrNotAvailable
	}
	return nil
}

func normalizeVersionHandle(handle string) string {
	if strings.HasPrefix(handle, versionTokenPrefix) {
		return normalizeVersionToken(handle)
	}
	return normalizeVersionUUID(handle)
}

func normalizeVersionUUID(handle string) string {
	if len(handle) == 36 {
		if handle[8] != '-' || handle[13] != '-' || handle[18] != '-' || handle[23] != '-' {
			return ""
		}
		handle = strings.ReplaceAll(handle, "-", "")
	}
	if len(handle) != 32 {
		return ""
	}
	id, err := hex.DecodeString(handle)
	if err != nil || id[6]>>4 != 4 || id[8]>>6 != 2 {
		return ""
	}
	return versionUUID(id)
}
