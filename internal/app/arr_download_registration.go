package app

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/braedonsaunders/ether/internal/arrdownload"
	"github.com/braedonsaunders/ether/internal/collections"
	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/store"
)

func (a *App) downloadConnection(id string) (config.ArrIntegration, bool) {
	cfg := a.cfg.Read()
	for _, row := range cfg.ArrIntegrations {
		if row.ID != id {
			continue
		}
		if row.DownloadClient.CompletedPath == "" {
			row.DownloadClient.CompletedPath = filepath.Join(a.opts.DataDir, "arr-completed")
		}
		if row.DownloadClient.EtherURL == "" {
			row.DownloadClient.EtherURL, _ = frontendPublishedOrigin(cfg, "plex", false)
		}
		return row, true
	}
	return config.ArrIntegration{}, false
}

func arrDownloadDefinitions(row config.ArrIntegration, secret string) []collections.ArrDownloadClient {
	// This opaque suffix is stable after a lost response, and identifies the
	// clients Ether owns without exposing any of the submitted credentials.
	markerHash := sha256.Sum256([]byte("arr-download-client/" + secret))
	marker := hex.EncodeToString(markerHash[:8])
	base, err := url.Parse(row.DownloadClient.EtherURL)
	if err != nil {
		base = &url.URL{}
	}
	ssl := base.Scheme == "https"
	port, _ := strconv.Atoi(base.Port())
	if port == 0 {
		port = 80
		if ssl {
			port = 443
		}
	}
	category := "movieCategory"
	if row.Kind == "sonarr" {
		category = "tvCategory"
	}
	makeClient := func(implementation, protocol, route string, credentials ...collections.ArrDownloadField) collections.ArrDownloadClient {
		return collections.ArrDownloadClient{
			Name: "Ether " + protocol + " (" + marker + ")", Implementation: implementation, ConfigContract: implementation + "Settings",
			Priority: 1, Enable: true, RemoveCompletedDownloads: true, RemoveFailedDownloads: true,
			Fields: append([]collections.ArrDownloadField{
				{Name: "host", Value: base.Hostname()}, {Name: "port", Value: port}, {Name: "useSsl", Value: ssl},
				{Name: "urlBase", Value: strings.TrimRight(base.Path, "/") + arrdownload.Prefix + row.ID + "/" + route},
				{Name: category, Value: arrdownload.Category},
			}, credentials...),
		}
	}
	return []collections.ArrDownloadClient{
		makeClient("QBittorrent", "Torrents", "qb", collections.ArrDownloadField{Name: "username", Value: "ether"}, collections.ArrDownloadField{Name: "password", Value: secret}),
		makeClient("Sabnzbd", "Usenet", "sab", collections.ArrDownloadField{Name: "apiKey", Value: secret}),
	}
}

func (a *App) refreshArrDownloadClients(ctx context.Context) {
	if a.arrDownloads == nil {
		return
	}
	a.arrMu.Lock()
	defer a.arrMu.Unlock()
	cfg := a.cfg.Read()
	useUsenet := false
	for _, p := range cfg.Usenet.Providers {
		useUsenet = useUsenet || p.Enabled && p.Host != ""
	}
	for _, row := range cfg.ArrIntegrations {
		effective, ok := a.downloadConnection(row.ID)
		if !ok || ctx.Err() != nil {
			continue
		}
		if err := a.syncArrDownloadClient(ctx, effective, useUsenet, false); err != nil && ctx.Err() == nil {
			a.log.Debug("Arr download client setup", "connection", row.ID, "err", err)
		}
	}
}

func (a *App) syncArrDownloadClient(ctx context.Context, row config.ArrIntegration, useUsenet, removing bool) error {
	if a.arrDownloads == nil {
		return nil
	}
	enabled := row.HandlesDownloads() && !row.Disabled && !removing
	var target, current string
	var lastAttempt int64
	var ids [2]int
	err := a.db.QueryRowContext(ctx, `SELECT target,registration_fingerprint,registration_at,torrent_client,usenet_client FROM arr_download_connections WHERE connection_id=?`, row.ID).Scan(&target, &current, &lastAttempt, &ids[0], &ids[1])
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if !enabled && target == "" {
		return nil
	}
	secret, err := a.arrDownloads.Secret(ctx, row.ID)
	if err != nil {
		return err
	}
	fingerprint := arrRegistrationFingerprint(row, enabled, useUsenet)
	if !removing && current == fingerprint && time.Since(time.Unix(lastAttempt, 0)) < 5*time.Minute {
		return nil
	}

	switch {
	case target != "" && target != row.URL:
		err = errors.New("Restore the previous Radarr or Sonarr URL before changing the download client")
	case enabled && row.DownloadClient.EtherURL == "":
		err = errors.New("Enter the address Radarr or Sonarr uses to reach Ether")
	default:
		if enabled {
			err = os.MkdirAll(filepath.Join(row.DownloadClient.CompletedPath, row.ID), 0o750)
			if err != nil {
				err = errors.New("Ether could not create the completed folder")
				break
			}
		}
		// Record the destination before talking to the arr. A lost create
		// response can then be reconciled even when the switch was turned off.
		target = row.URL
		if _, writeErr := a.db.ExecContext(ctx, `UPDATE arr_download_connections SET target=? WHERE connection_id=?`, target, row.ID); writeErr != nil {
			return writeErr
		}
		err = collections.SyncArrDownloadClients(ctx, row, arrDownloadDefinitions(row, secret), &ids, enabled, useUsenet)
		if err == nil && !enabled {
			target = ""
		}
	}
	message := ""
	if err != nil {
		message = err.Error()
	}
	_, writeErr := a.db.ExecContext(ctx, `UPDATE arr_download_connections SET target=?,registered=?,registration_error=?,registration_at=?,registration_fingerprint=?,torrent_client=?,usenet_client=? WHERE connection_id=?`,
		target, store.BoolInt(err == nil && enabled), message, time.Now().Unix(), fingerprint, ids[0], ids[1], row.ID)
	return errors.Join(err, writeErr)
}

func arrRegistrationFingerprint(row config.ArrIntegration, enabled, useUsenet bool) string {
	data, _ := json.Marshal(row)
	sum := sha256.Sum256(append(data, byte(store.BoolInt(enabled)), byte(store.BoolInt(useUsenet))))
	return hex.EncodeToString(sum[:])
}
