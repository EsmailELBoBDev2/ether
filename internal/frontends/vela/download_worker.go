package vela

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/braedonsaunders/ether/internal/blobcache"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/transcode"
)

var (
	errPreparedPolicy = errors.New("download policy changed")
	errPreparedLimit  = errors.New("download quota reached")
)

type preparedQuota interface {
	ReservePreparedDownload(context.Context, *sql.Tx, *core.User, core.RatingKey, string, int64, bool) (core.DownloadLimitDecision, error)
}

func (i *instance) insertPrepared(ctx context.Context, j preparedJob, viewer *core.Viewer) (bool, error) {
	tx, err := i.lockPrepared(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var waiting, personal int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(SUM(CASE WHEN viewer_id=? THEN 1 ELSE 0 END),0)
		FROM vela_download_jobs WHERE state='queued' AND lease_until>?`, j.Viewer, j.Created).Scan(&waiting, &personal); err != nil {
		return false, err
	}
	if waiting >= 32 || personal >= 2 {
		return false, nil
	}
	policy, ok := i.host.ViewerPolicy.(preparedQuota)
	if !ok {
		return false, errPreparedPolicy
	}
	decision, err := policy.ReservePreparedDownload(ctx, tx, viewer, j.Title, j.ID, j.Estimate, false)
	if err != nil {
		return false, err
	}
	if !decision.Allowed {
		return false, errPreparedLimit
	}
	payload, err := json.Marshal(j.preparedPayload)
	if err != nil {
		return false, err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO vela_download_jobs (`+preparedColumns+`, lease_until)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, j.ID, j.Viewer, j.Device, j.Key, j.Digest, j.Title, j.Node, j.Boot,
		j.State, j.Created, j.Changed, j.Expires, string(payload), i.serverNow().Add(preparedLease).UnixMilli())
	if err != nil {
		return false, err
	}
	return true, tx.Commit()
}

func (i *instance) claimPrepared(ctx context.Context, j *preparedJob) (bool, error) {
	tx, err := i.lockPrepared(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var active, personal int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(SUM(CASE WHEN viewer_id=? THEN 1 ELSE 0 END),0)
		FROM vela_download_jobs WHERE state IN ('preparing','encoding','finalizing') AND lease_until>?`,
		j.Viewer, i.serverNow().UnixMilli()).Scan(&active, &personal); err != nil {
		return false, err
	}
	cfg := i.host.HostConfig().Downloads
	global, perViewer := cfg.MaxConcurrent, cfg.MaxConcurrentPerUser
	if global <= 0 {
		global = 2
	}
	if perViewer <= 0 {
		perViewer = 1
	}
	if active >= global || personal >= perViewer {
		return false, nil
	}
	next := *j
	next.State = "preparing"
	changed, err := i.writePrepared(ctx, tx, next, j.State)
	if err != nil || !changed {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	*j = next
	return true, nil
}

func (i *instance) runPrepared(parent context.Context, j preparedJob, options downloadOptions, access ticketAccess) {
	ctx, stop := context.WithCancel(parent)
	defer stop()
	id, boot := j.ID, j.Boot
	heartbeatDone := make(chan struct{})
	go func() {
		defer close(heartbeatDone)
		t := time.NewTicker(5 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				now := i.serverNow()
				res, err := i.db.ExecContext(ctx, `UPDATE vela_download_jobs SET lease_until=?
					WHERE id=? AND boot=? AND lease_until>? AND state IN ('queued','preparing','encoding','finalizing')`,
					now.Add(preparedLease).UnixMilli(), id, boot, now.UnixMilli())
				if err == nil {
					if n, _ := res.RowsAffected(); n == 1 {
						continue
					}
				}
				stop()
				return
			}
		}
	}()
	defer func() { stop(); <-heartbeatDone }()
	err := i.convertPrepared(ctx, &j, options, access)
	if err == nil || i.ctx.Err() != nil {
		return
	}
	// A cancelled job or a lost lease fences this worker from publication.
	finish, cancel := context.WithTimeout(i.ctx, 5*time.Second)
	defer cancel()
	prior := j.State
	j.State, j.Progress, j.Problem = "failed", nil, "conversion_failed"
	switch {
	case errors.Is(err, errPreparedPolicy):
		j.Problem = "download_not_allowed"
	case errors.Is(err, errPreparedLimit):
		j.Problem = "download_limit"
	case errors.Is(err, core.ErrSourceChanged), errors.Is(err, core.ErrVersionUnavailable):
		j.Problem = "quality_changed"
	case errors.Is(err, core.ErrDownloadBudget), errors.Is(err, blobcache.ErrTooLarge), errors.Is(err, blobcache.ErrQuotaFull):
		j.Problem = "download_storage_full"
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, transcode.ErrDownloadPreempted):
		j.Problem = "resource_capacity"
	}
	if changed, _ := i.finishPrepared(finish, j, prior, nil); changed {
		i.recordPreparedFailure(j)
	}
}

func (i *instance) convertPrepared(ctx context.Context, j *preparedJob, options downloadOptions, access ticketAccess) error {
	for {
		v, err := i.preparedViewer(ctx, access, *j, options.caps, true)
		if err != nil {
			return err
		}
		claimed, err := i.claimPrepared(ctx, j)
		if err != nil {
			return err
		}
		if claimed {
			err = i.encodePrepared(ctx, j, options, access, v)
			if !errors.Is(err, transcode.ErrDownloadPreempted) {
				return err
			}
			prior := j.State
			next := *j
			next.State, next.Progress = "queued", nil
			if changed, e := i.writePrepared(ctx, i.db, next, prior); e != nil || !changed {
				return err
			}
			*j = next
		}
		timer := time.NewTimer(3 * time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

func (i *instance) encodePrepared(ctx context.Context, j *preparedJob, options downloadOptions, access ticketAccess, viewer *frontend.Viewer) error {
	p := i.prepared
	var kind *core.KindInput
	if j.Title.IsPluginKey() || j.Title.IsLocalFileKey() {
		if p.KindSource == nil {
			return core.ErrNotAvailable
		}
		var err error
		kind, err = p.KindSource(ctx, viewer, j.Title)
		if err != nil {
			return err
		}
	}
	return p.WithSource(ctx, viewer, j.Title, options.caps, j.ID, j.Release, kind,
		func(source *core.PlaySession, url, revision string) error {
			var match *core.QualityVariant
			variants := p.Encoder.ExplicitVariants(source.Info, options.caps, options.offline)
			for index := range variants {
				recipe := &variants[index]
				if recipe.Rung == j.Recipe.Rung && recipe.Decision.AudioCodec == j.Recipe.Decision.AudioCodec {
					match = recipe
					break
				}
			}
			if match == nil {
				return core.ErrSourceChanged
			}
			j.Fingerprint = revision
			return i.stagePrepared(ctx, j, options, access, source, url, *match)
		})
}

func (i *instance) stagePrepared(ctx context.Context, j *preparedJob, options downloadOptions, access ticketAccess, source *core.PlaySession, input string, recipe core.QualityVariant) error {
	info := source.Info
	ns := i.preparedPool()
	part, err := ns.OpenPartial(ctx, j.ID)
	if err != nil {
		return err
	}
	defer part.Close()
	defer part.Discard()
	if info.Duration <= 0 {
		return core.ErrSourceChanged
	}
	// Reserve for the peak mux rate and for faststart rewriting. FFmpeg's
	// file-size guard uses a smaller bound within this reservation.
	maxBytes := int64(float64(recipe.Rung.Bandwidth)*info.Duration.Seconds()/8) + 8<<20
	var out *core.MediaInfo
	phase := func(state string) error {
		next := *j
		next.State, next.Progress = state, nil
		changed, err := i.writePrepared(ctx, i.db, next, j.State)
		if err != nil {
			return err
		}
		if !changed {
			return context.Canceled
		}
		*j = next
		return nil
	}
	err = part.ExternalStage(maxBytes, maxBytes, func(path string) error {
		var previous time.Time
		var err error
		out, err = i.prepared.Encoder.ExplicitDownload(ctx, core.DownloadRemuxRequest{InputURL: input, Info: info,
			ViewerID: j.Viewer, Caps: options.caps}, recipe, path, maxBytes, phase, func(fraction float64) {
			now := i.serverNow()
			if now.Sub(previous) >= time.Second {
				previous = now
				fraction = min(fraction, 0.999)
				j.Progress = &fraction
				_, _ = i.writePrepared(ctx, i.db, *j, "encoding")
			}
		})
		return err
	})
	if err != nil {
		return err
	}
	if !options.offline.Supports(*out, -1) {
		return core.ErrSourceChanged
	}
	v, err := i.preparedViewer(ctx, access, *j, options.caps, true)
	if err != nil {
		return err
	}
	artifact, err := part.Commit(ctx, j.ID)
	if err != nil {
		return err
	}
	published := false
	defer func() {
		if !published {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			_, _ = ns.RemoveAlias(cleanup, j.ID)
		}
	}()
	f, err := ns.Open(artifact.Ref)
	if err != nil {
		return err
	}
	defer f.Close()
	digest, err := artifact.Ref.Hash()
	if err != nil {
		return err
	}
	expiry := time.Duration(i.host.HostConfig().Downloads.Expiry)
	if expiry <= 0 {
		expiry = 24 * time.Hour
	}
	next := *j
	next.State, next.Artifact, next.Size, next.Media = "ready", artifact.Ref, artifact.Size, out
	next.Expires = i.serverNow().Add(expiry).UnixMilli()
	next.ETag = `"sha256-` + digest + `"`
	// Sidecar lookup uses the acquired release's identity and the new MP4's
	// embedded tracks, so the grant never reports a discarded source track.
	subtitleSource := &frontend.OfflineDownloadSource{Release: j.Release, Size: info.Size, Media: *out}
	if source.Resolution != nil {
		subtitleSource.ReleaseName = source.Resolution.Release.Name
	}
	next.SidecarTracks, next.Sidecars = i.downloadSidecars(ctx, v, &options.title, subtitleSource, "")
	next.Markers = i.skipMarkers(ctx, j.Title, *out, options.declared.Features.RecapPreviewMarkers)
	published, err = i.finishPrepared(ctx, next, j.State, v)
	if err == nil && !published {
		err = context.Canceled
	}
	return err
}

func (i *instance) finishPrepared(ctx context.Context, j preparedJob, prior string, viewer *core.Viewer) (bool, error) {
	tx, err := i.lockPrepared(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	changed, err := i.writePrepared(ctx, tx, j, prior)
	if err != nil || !changed {
		return false, err
	}
	if viewer != nil {
		quota := i.host.ViewerPolicy.(preparedQuota)
		decision, err := quota.ReservePreparedDownload(ctx, tx, viewer, j.Title, j.ID, j.Size, true)
		if err != nil {
			return false, err
		}
		if !decision.Allowed {
			return false, errPreparedLimit
		}
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM safety_prepared_download_reservations WHERE id=?", j.ID); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

func (i *instance) checkPreparedFile(ctx context.Context, j preparedJob) preparedJob {
	if j.State != "ready" || j.Node != i.prepared.node && (!i.prepared.SharedPool || j.PoolID != i.prepared.PoolID) {
		return j
	}
	if j.Expires <= i.serverNow().UnixMilli() {
		i.expirePreparedFile(ctx, &j)
		return j
	}
	if i.prepared.PoolReady() {
		ref, exists := i.preparedPool().LookupKey(j.ID)
		if !exists || ref != j.Artifact {
			i.expirePreparedFile(ctx, &j)
		}
	}
	return j
}

func (i *instance) expirePreparedFile(ctx context.Context, j *preparedJob) {
	j.State = "expired"
	_, _ = i.writePrepared(ctx, i.db, *j, "ready")
}

func (i *instance) deletePreparedFile(ctx context.Context, j preparedJob) {
	if j.PoolID != i.prepared.PoolID || !i.prepared.SharedPool && j.Node != i.prepared.node || !i.prepared.PoolReady() {
		return
	}
	removed, err := i.preparedPool().RemoveAlias(ctx, j.ID)
	if removed && err == nil && j.Artifact != "" {
		j.Artifact = ""
		_, _ = i.writePrepared(ctx, i.db, j, j.State)
	}
}

func (i *instance) sweepPrepared(ctx context.Context) {
	rows, err := i.db.QueryContext(ctx, "SELECT "+preparedColumns+` FROM vela_download_jobs WHERE
		(state='ready' AND expires<=?) OR state IN ('failed','cancelled','expired')`, i.serverNow().UnixMilli())
	if err != nil {
		return
	}
	var jobs []preparedJob
	for rows.Next() {
		if j, err := scanPrepared(rows); err == nil {
			jobs = append(jobs, j)
		}
	}
	_ = rows.Close()
	for _, j := range jobs {
		if j.State == "ready" {
			if !i.prepared.SharedPool && j.Node != i.prepared.node {
				continue
			}
			i.expirePreparedFile(ctx, &j)
		}
		i.deletePreparedFile(ctx, j)
	}
}

// A crash can leave a published cache alias without a job, for example
// after the owning viewer was deleted. New jobs always exist before their
// alias appears, so a missing owner is safe to retire under the pool lease.
func (i *instance) reconcilePreparedFiles(ctx context.Context) {
	if !i.prepared.PoolReady() {
		return
	}
	ns := i.preparedPool()
	keys, err := ns.AliasKeys(ctx)
	if err != nil {
		return
	}
	for _, key := range keys {
		var id string
		err := i.db.QueryRowContext(ctx, "SELECT id FROM vela_download_jobs WHERE id=?", key).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			_, _ = ns.RemoveAlias(ctx, key)
		}
	}
}
