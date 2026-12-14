package vela

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/braedonsaunders/ether/internal/blobcache"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/frontend/kit/ids"
	"github.com/braedonsaunders/ether/internal/transcode"
)

const preparedLease = time.Minute

type PreparedDownloads struct {
	Pool       *blobcache.Cache
	PoolReady  func() bool
	Node       string
	PoolID     string
	SharedPool bool
	Encoder    *transcode.DownloadRemuxer
	WithSource func(context.Context, *core.Viewer, core.RatingKey, core.ClientCaps, string, string, *core.KindInput, func(*core.PlaySession, string, string) error) error
	KindSource func(context.Context, *core.Viewer, core.RatingKey) (*core.KindInput, error)
	Viewer     func(context.Context, int64) (*core.Viewer, error)
	Forward    func(http.ResponseWriter, *http.Request, string) bool
	ReachNode  func(context.Context, string) bool
	Failure    func(core.RatingKey, int64, string, string, string)
}

type preparedDownloads struct {
	PreparedDownloads
	node, boot string
	mu         sync.Mutex
	cancel     map[string]context.CancelFunc
	wg         sync.WaitGroup
	closed     bool
}

func (p *preparedDownloads) available() bool {
	return p.PoolReady != nil && p.PoolReady() && p.Encoder.ExplicitAvailable()
}

func (i *instance) startPrepared(deps *PreparedDownloads) error {
	if deps == nil || i.db == nil || deps.Pool == nil || deps.Encoder == nil || deps.WithSource == nil {
		return nil
	}
	boot, err := mintReadTicketToken()
	if err != nil {
		return err
	}
	p := &preparedDownloads{PreparedDownloads: *deps, node: deps.Node, boot: boot, cancel: make(map[string]context.CancelFunc)}
	i.prepared = p
	i.maintainPrepared(i.ctx, true)
	i.sweepPrepared(i.ctx)
	i.reconcilePreparedFiles(i.ctx)
	p.wg.Go(func() {
		timer := time.NewTicker(20 * time.Second)
		defer timer.Stop()
		for {
			select {
			case <-i.ctx.Done():
				return
			case <-timer.C:
				i.maintainPrepared(i.ctx, false)
				i.sweepPrepared(i.ctx)
			}
		}
	})
	return nil
}

func (i *instance) preparedPool() *blobcache.Namespace {
	budget := i.host.HostConfig().Downloads.DiskBudgetBytes
	if budget <= 0 {
		budget = 20 << 30
	}
	return i.prepared.Pool.Namespace("vela-prepared-downloads", blobcache.Quota{MaxBytes: budget})
}

func (i *instance) recordPreparedFailure(j preparedJob) {
	if i.prepared.Failure != nil {
		i.prepared.Failure(j.Title, j.Viewer, j.ID, j.Problem, j.Name)
	}
}

func (i *instance) prepareDownload(w http.ResponseWriter, r *http.Request) {
	v, credential, err := i.viewer(r)
	if err != nil {
		i.downloadError(w, r, 401, "authentication", "authentication_failed", 0)
		return
	}
	ctx := r.Context()
	dev := requestDevice(r)
	requestKey := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	var req struct {
		VersionID string `json:"versionId"`
		QualityID string `json:"qualityId"`
	}
	if body(r, &req) != nil || dev.ID == "" || requestKey == "" || len(requestKey) > 256 ||
		len(req.VersionID) > 512 || req.QualityID == "" || len(req.QualityID) > 128 {
		i.downloadError(w, r, 400, "request", "invalid_request", 0)
		return
	}
	title, err := key(r)
	if err != nil {
		i.downloadError(w, r, 404, "not-found", "not_found", 0)
		return
	}
	if _, allowed := i.downloadPolicy(v); !allowed {
		i.downloadError(w, r, 403, "policy", "download_not_allowed", 0)
		return
	}
	if i.prepared == nil {
		i.downloadError(w, r, 422, "source", "quality_unavailable", 0)
		return
	}
	requestKey = hash(requestKey)
	raw, _ := ctx.Value(bodyKey{}).(json.RawMessage)
	digest := hashJSON([]any{title, raw})
	replay := func(j preparedJob) {
		if j.Digest != digest {
			i.downloadError(w, r, 409, "request", "idempotency_conflict", 0)
			return
		}
		if !i.preparedVisible(ctx, v, dev, j.Title) {
			i.downloadError(w, r, 404, "not-found", "not_found", 0)
			return
		}
		i.answerPrepared(w, r, i.checkPreparedFile(ctx, j), true)
	}
	if j, err := i.preparedByKey(ctx, requestKey, v.ID, dev.ID); err == nil {
		replay(j)
		return
	} else if !errors.Is(err, sql.ErrNoRows) {
		i.downloadError(w, r, 503, "capacity", "resource_capacity", 5)
		return
	}
	options, ok := i.projectDownloadOptions(w, r, v, req.VersionID)
	if !ok {
		return
	}
	var selected downloadOption
	for _, option := range options.Options {
		if option.Mode == "convert" && option.ID == req.QualityID {
			selected = option
			break
		}
	}
	if selected.ID == "" {
		code, status := "quality_changed", 409
		if req.QualityID == "original" || !i.preparedAvailable(v) {
			code, status = "quality_unavailable", 422
		}
		i.downloadError(w, r, status, "source", code, 0)
		return
	}
	grant, err := i.grantScope(ctx, credential, dev)
	if err != nil {
		fail(w, err, r)
		return
	}
	access := ticketAccess{viewerID: v.ID, scope: grant, device: dev, key: title}
	id, err := mintReadTicketToken()
	if err != nil {
		fail(w, err, r)
		return
	}
	p := i.prepared
	now := i.serverNow()
	j := preparedJob{ID: id, Viewer: v.ID, Device: dev.ID, Key: requestKey, Digest: digest,
		Title: title, Node: p.node, Boot: p.boot, State: "queued", Created: now.UnixMilli(), Changed: now.UnixMilli(),
		preparedPayload: preparedPayload{Version: options.VersionID, Release: options.release,
			Name: options.title.Title, PoolID: p.PoolID, Recipe: selected.recipe, Estimate: selected.Estimate, Remote: options.caps.Remote, Delegated: v.Delegated}}
	accepted, err := i.insertPrepared(ctx, j, v)
	if errors.Is(err, errPreparedLimit) {
		i.downloadError(w, r, 429, "policy", "download_limit", 0)
		return
	}
	if err != nil {
		if existing, lookup := i.preparedByKey(ctx, requestKey, v.ID, dev.ID); lookup == nil {
			replay(existing)
			return
		}
		i.downloadError(w, r, 503, "capacity", "resource_capacity", 5)
		return
	}
	if !accepted {
		i.downloadError(w, r, 429, "capacity", "try_again_later", 30)
		return
	}
	p.mu.Lock()
	if !p.closed {
		jobCtx, cancel := context.WithTimeout(i.ctx, 6*time.Hour)
		p.cancel[j.ID] = cancel
		p.wg.Go(func() {
			defer cancel()
			defer func() {
				p.mu.Lock()
				delete(p.cancel, j.ID)
				p.mu.Unlock()
			}()
			i.runPrepared(jobCtx, j, options, access)
		})
	}
	p.mu.Unlock()
	i.answerPrepared(w, r, j, true)
}

func (i *instance) preparedVisible(ctx context.Context, v *frontend.Viewer, dev frontend.Device, k frontend.RatingKey) bool {
	if _, allowed := i.downloadPolicy(v); !allowed || !i.host.HostConfig().OperatorPolicy().Allows(frontend.OperatorDownloads) {
		return false
	}

	detail, err := i.downloadItem(ctx, frontend.ItemRequest{Viewer: v, Device: dev, Key: k})
	return err == nil && detail.Title.Key == k && detail.Unavailable == nil &&
		!detail.Title.IsFutureRelease(i.serverNow()) && (detail.CanPlay == nil || *detail.CanPlay)
}

func (i *instance) preparedViewer(ctx context.Context, access ticketAccess, j preparedJob, caps core.ClientCaps, worker bool) (*frontend.Viewer, error) {
	current := func() (*core.Viewer, error) { return access.currentViewer(ctx, i.host.Identity) }
	if worker && i.prepared.Viewer != nil {
		current = func() (*core.Viewer, error) { return i.prepared.Viewer(ctx, j.Viewer) }
	}
	v, err := current()
	if err != nil || v == nil {
		return nil, errPreparedPolicy
	}
	if worker && j.Delegated {
		who := *v
		who.Delegated = true
		v = &who
	}
	if !i.preparedVisible(ctx, v, access.device, j.Title) || !i.preparedPolicyAllows(v) || worker && !i.prepared.available() {
		return nil, errPreparedPolicy
	}
	if p, ok := i.host.ViewerPolicy.(frontend.PlaybackConfirmationPolicy); ok {
		v, err = p.ConfirmPlayback(ctx, v, j.Remote, i.serverNow())
		if err != nil || v == nil {
			return nil, errPreparedPolicy
		}
	}
	caps.Remote = j.Remote
	if i.host.Capabilities != nil {
		caps.Protocol = "vela"
		caps.ClientID = frontend.PlaybackClientID("vela", access.device.ID)
		caps.DeviceName, caps.Platform = access.device.DeviceName, access.device.Platform
		applied := i.host.Capabilities.ApplyClientRules(i.host.HostConfig().Quality, caps, v, core.MediaAny)
		caps.MaxHeight = lowerDownloadHeight(caps.MaxHeight, applied.MaxHeight)
		if !applied.DefaultRemoteBitrate {
			caps.MaxBitrateKbps = lowerDownloadHeight(caps.MaxBitrateKbps, applied.MaxBitrateKbps)
		}
		caps.NoVideoTranscode = caps.NoVideoTranscode || applied.NoVideoTranscode
	}
	caps = i.downloadQualityLimits(v, caps)
	if caps.NoVideoTranscode || caps.MaxHeight > 0 && j.Recipe.Rung.Height > caps.MaxHeight ||
		caps.MaxBitrateKbps > 0 && j.Recipe.Rung.Bandwidth > caps.MaxBitrateKbps*1000 {
		return nil, errPreparedPolicy
	}
	blocked, err := i.host.OfflineDownloads.ReleaseBlocked(ctx, j.Release)
	if err != nil || blocked {
		return nil, core.ErrSourceChanged
	}
	return v, nil
}

func (i *instance) answerPrepared(w http.ResponseWriter, r *http.Request, j preparedJob, prepare bool) {
	if prepare {
		w.Header().Set("Location", "/vela/v0/downloads/"+j.ID)
	}
	if j.State == "expired" || j.State == "ready" && j.Expires <= i.serverNow().UnixMilli() {
		i.downloadError(w, r, 410, "source", "download_expired", 0)
		return
	}
	out := object{"id": j.ID, "state": j.State, "progress": nil}
	status := http.StatusOK
	if j.pending() {
		out["pollAfterSeconds"] = 3
		if j.Progress != nil {
			out["progress"] = *j.Progress
		}
		if prepare {
			status = http.StatusAccepted
		}
	}
	switch j.State {
	case "ready":
		out["progress"], out["byteLength"], out["etag"], out["expiresAt"] = 1, j.Size, j.ETag, time.UnixMilli(j.Expires).UTC()
	case "failed":
		class := "source"
		switch j.Problem {
		case "server_restarted", "resource_capacity", "download_storage_full":
			class = "capacity"
		case "download_not_allowed", "download_limit":
			class = "policy"
		}
		out["error"] = object{"class": class, "code": j.Problem,
			"message": preparedDownloadMessage(j.Problem, requestDevice(r).Language), "retry": object{"allowed": true}}
	}
	send(w, status, out)
}

func (i *instance) preparedRequest(w http.ResponseWriter, r *http.Request) (preparedJob, ticketAccess, *frontend.Viewer, bool) {
	var none ticketAccess
	v, credential, err := i.viewer(r)
	if err != nil {
		i.downloadError(w, r, 401, "authentication", "authentication_failed", 0)
		return preparedJob{}, none, nil, false
	}
	dev := requestDevice(r)
	if i.prepared == nil || dev.ID == "" {
		i.downloadError(w, r, 404, "not-found", "not_found", 0)
		return preparedJob{}, none, nil, false
	}
	j, err := i.preparedByID(r.Context(), r.PathValue("job"), v.ID, dev.ID)
	if err != nil || !i.preparedVisible(r.Context(), v, dev, j.Title) {
		i.downloadError(w, r, 404, "not-found", "not_found", 0)
		return preparedJob{}, none, nil, false
	}
	grant, err := i.grantScope(r.Context(), credential, dev)
	if err != nil {
		fail(w, err, r)
		return preparedJob{}, none, nil, false
	}
	return j, ticketAccess{viewerID: v.ID, device: dev, key: j.Title, scope: grant}, v, true
}

func (i *instance) statusPrepared(w http.ResponseWriter, r *http.Request) {
	if j, _, _, ok := i.preparedRequest(w, r); ok {
		j = i.checkPreparedFile(r.Context(), j)
		i.answerPrepared(w, r, j, false)
	}
}

func (i *instance) cancelPrepared(w http.ResponseWriter, r *http.Request) {
	j, _, _, ok := i.preparedRequest(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	j = i.checkPreparedFile(ctx, j)
	if j.State == "expired" || j.State == "ready" && j.Expires <= i.serverNow().UnixMilli() {
		i.downloadError(w, r, 410, "source", "download_expired", 0)
		return
	}
	if j.State != "cancelled" {
		if err := i.cancelPreparedJob(ctx, j.ID); err != nil {
			i.downloadError(w, r, 503, "capacity", "resource_capacity", 5)
			return
		}
	}

	p := i.prepared
	p.mu.Lock()
	if cancel := p.cancel[j.ID]; cancel != nil {
		cancel()
	}
	p.mu.Unlock()
	j.State, j.Progress = "cancelled", nil
	i.deletePreparedFile(ctx, j)
	i.answerPrepared(w, r, j, false)
}

func (i *instance) grantPrepared(w http.ResponseWriter, r *http.Request) {
	j, access, _, ok := i.preparedRequest(w, r)
	if !ok {
		return
	}
	var req struct{}
	if body(r, &req) != nil {
		i.downloadError(w, r, 400, "request", "invalid_request", 0)
		return
	}
	j = i.checkPreparedFile(r.Context(), j)
	if j.State == "expired" || j.State == "ready" && j.Expires <= i.serverNow().UnixMilli() {
		i.downloadError(w, r, 410, "source", "download_expired", 0)
		return
	}
	if j.State != "ready" || j.Media == nil {
		i.downloadError(w, r, 409, "source", "download_not_ready", 0)
		return
	}
	if !i.preparedCanReach(r.Context(), j) {
		i.downloadError(w, r, 503, "capacity", "resource_capacity", 5)
		return
	}
	if _, err := i.preparedViewer(r.Context(), access, j, core.ClientCaps{}, false); err != nil {
		i.downloadError(w, r, 403, "policy", "download_not_allowed", 0)
		return
	}
	now := i.serverNow()
	expiry := now.Add(downloadTicketTTL)
	if end := time.UnixMilli(j.Expires); end.Before(expiry) {
		expiry = end
	}
	token, err := i.sealPreparedTicket(j, access, expiry)
	if err != nil {
		fail(w, err, r)
		return
	}
	filename := downloadFilename("", j.Name) + ".mp4"
	c := i.negotiatedClientFor(r, access.device)
	audio, subs := offlineDownloadTracks(*j.Media, c.SubtitleFormats)
	downloadURL := "/vela/v0/download/" + token
	for _, track := range j.SidecarTracks {
		// The stored relative URL has no grant scope or credential.
		if suffix, ok := track["url"].(string); ok {
			url := downloadURL + suffix
			track["url"] = url
			track["delivery"] = object{"kind": "external", "format": "webvtt", "url": url}
			subs = append(subs, track)
		}
	}
	send(w, http.StatusOK, downloadGrant{TitleID: ids.RatingKeyGUID(j.Title), VersionID: j.Version,
		URL: downloadURL, ExpiresAt: expiry.UTC(), ETag: j.ETag, SourceID: strings.Trim(j.ETag, `"`),
		ByteLength: j.Size, MIMEType: "video/mp4", Filename: filename, Container: "mp4",
		OriginalVideo: originalVideo(*j.Media), AudioTracks: audio, SubtitleTracks: subs, Chapters: chapters(*j.Media), Markers: j.Markers})
}

func (i *instance) cancelPreparedJob(ctx context.Context, id string) error {
	tx, err := i.lockPrepared(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE vela_download_jobs SET state='cancelled', changed=?
		WHERE id=? AND state<>'cancelled'`, i.serverNow().UnixMilli(), id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM safety_prepared_download_reservations WHERE id=?", id); err != nil {
		return err
	}
	return tx.Commit()
}
