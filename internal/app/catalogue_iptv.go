package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/braedonsaunders/ether/internal/admin"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/livetv"
	"github.com/braedonsaunders/ether/internal/store"
)

type catalogueKindCounts struct {
	Titles    int `json:"titles"`
	Matched   int `json:"matched"`
	Unmatched int `json:"unmatched"`
	Listed    int `json:"listed"`
}

func parseCatalogueKindCounts(raw string) (map[string]catalogueKindCounts, int) {
	if strings.TrimSpace(raw) == "" {
		return nil, 0
	}
	var counts map[string]catalogueKindCounts
	if err := json.Unmarshal([]byte(raw), &counts); err != nil || len(counts) == 0 {
		return nil, 0
	}
	totalUnmatched := 0
	for _, entry := range counts {
		totalUnmatched += entry.Unmatched
	}
	return counts, totalUnmatched
}

func iptvNotProviderAdultSQL(d store.Dialect) string {
	var extracted string
	if d == store.Postgres {
		extracted = `v.data::jsonb->>'is_adult'`
	} else {
		extracted = `CAST(json_extract(v.data,'$.is_adult') AS TEXT)`
	}
	return `v.is_adult = 0 AND CASE WHEN v.data LIKE '{%' THEN TRIM(LOWER(COALESCE(` + extracted + `,''))) ELSE '' END NOT IN ('1','true','yes','on')`
}

func (a *App) iptvVODSources(ctx context.Context, includeDisabled bool) ([]livetv.VODSourceSummary, error) {
	if a.livetv == nil {
		return nil, nil
	}
	return a.livetv.VODSources(ctx, includeDisabled)
}

func (a *App) iptvVODSource(ctx context.Context, providerID string) (livetv.VODSourceSummary, bool, error) {
	if a.livetv == nil {
		return livetv.VODSourceSummary{}, false, nil
	}
	return a.livetv.VODSource(ctx, providerID)
}

func (a *App) iptvAttachedSources(ctx context.Context, libs []core.Library, existing []catalogueSource) []catalogueSource {
	seen := make(map[string]bool, len(existing))
	for _, src := range existing {
		seen[src.ID] = true
	}
	var extra []catalogueSource
	for _, lib := range libs {
		for _, id := range lib.Sources {
			if seen[id] {
				continue
			}
			providerID, ok := core.IPTVCatalogueProviderID(id)
			if !ok {
				continue
			}
			seen[id] = true
			src, found, err := a.iptvVODSource(ctx, providerID)
			name := providerID
			lastError := "This IPTV provider no longer exists"
			if err == nil && found {
				if src.Name != "" {
					name = src.Name
				}
				switch {
				case src.Disabled:
					lastError = "This IPTV provider is turned off"
				case !src.VOD:
					lastError = "Turn on Use for movies & shows for this IPTV provider"
				default:
					lastError = ""
				}
			}
			health := "unknown"
			if lastError != "" {
				health = "error"
			}
			extra = append(extra, catalogueSource{
				ID:            id,
				IntegrationID: providerID,
				Name:          name,
				Owner:         "IPTV",
				Group:         "iptv",
				MediaTypes:    []string{"movie", "show"},
				Enabled:       found && src.Enabled,
				Health:        health,
				LastError:     lastError,
				Libraries:     []catalogueLibrary{},
			})
		}
	}
	return extra
}

func (a *App) writeIPTVCatalogueError(ctx context.Context, id, reason string) error {
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	tx, err := a.db.BeginTx(writeCtx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	key := core.CatalogueSourceStorageKey(id)
	res, err := tx.ExecContext(writeCtx, `DELETE FROM libraries_catalogue_members WHERE source_id=?`, key)
	if err != nil {
		return err
	}
	deleted, _ := res.RowsAffected()
	if _, err := tx.ExecContext(writeCtx, `INSERT INTO libraries_catalogue_state(source_id,refreshed,item_count,last_error,listed,item_limit,kind_counts) VALUES(?,0,0,?,0,0,'')
		ON CONFLICT(source_id) DO UPDATE SET refreshed=0,item_count=0,last_error=excluded.last_error,listed=0,item_limit=0,kind_counts=''`, key, reason); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if deleted > 0 && a.catalog != nil {
		a.catalog.CatalogueSourcesChanged()
	}
	return nil
}

// syncIPTVCatalogue matches an Xtream provider's indexed VOD entries against
// catalog_titles by TMDB ID, incrementally syncing matched membership into
// libraries_catalogue_members and storing per-kind counts in
// libraries_catalogue_state.
func (a *App) syncIPTVCatalogue(ctx context.Context, id, providerID string) error {
	if a.db == nil {
		return nil
	}
	a.iptvSyncMu.Lock()
	defer a.iptvSyncMu.Unlock()
	src, found, err := a.iptvVODSource(ctx, providerID)
	if err != nil {
		return err
	}
	if !found {
		reason := "This IPTV provider no longer exists"
		_ = a.writeIPTVCatalogueError(ctx, id, reason)
		return errors.New(reason)
	}
	if src.Disabled {
		reason := "This IPTV provider is turned off"
		_ = a.writeIPTVCatalogueError(ctx, id, reason)
		return errors.New(reason)
	}
	if !src.VOD {
		reason := "Turn on Use for movies & shows for this IPTV provider"
		_ = a.writeIPTVCatalogueError(ctx, id, reason)
		return errors.New(reason)
	}

	notAdult := iptvNotProviderAdultSQL(store.DialectOf(a.db))
	rows, err := a.db.QueryContext(ctx, `
		SELECT DISTINCT t.key, t.type
		FROM xtream_vod v
		JOIN catalog_titles t
		  ON t.tmdb_id = v.tmdb
		 AND t.type = CASE v.kind WHEN 'series' THEN 'show' ELSE 'movie' END
		WHERE v.provider = ? AND v.tmdb > 0 AND t.adult = 0 AND `+notAdult, providerID)
	if err != nil {
		return err
	}
	defer rows.Close()
	var keys []core.RatingKey
	matchedTitlesByKind := map[string]int{"movie": 0, "show": 0}
	for rows.Next() {
		var key core.RatingKey
		var mediaType string
		if err := rows.Scan(&key, &mediaType); err != nil {
			return err
		}
		if key == 0 {
			continue
		}
		keys = append(keys, key)
		matchedTitlesByKind[mediaType]++
	}
	if err := rows.Err(); err != nil {
		return err
	}
	_ = rows.Close()

	countRows, err := a.db.QueryContext(ctx, `
		SELECT v.kind,
		       COUNT(*) AS total,
		       COALESCE(SUM(CASE WHEN `+notAdult+` AND v.tmdb > 0 AND EXISTS (
		           SELECT 1 FROM catalog_titles t
		           WHERE t.tmdb_id = v.tmdb
		             AND t.type = CASE v.kind WHEN 'series' THEN 'show' ELSE 'movie' END
		             AND t.adult = 0
		       ) THEN 1 ELSE 0 END), 0) AS matched_entries
		FROM xtream_vod v
		WHERE v.provider = ?
		GROUP BY v.kind`, providerID)
	if err != nil {
		return err
	}
	defer countRows.Close()
	kindCounts := map[string]catalogueKindCounts{
		"movie": {Titles: matchedTitlesByKind["movie"]},
		"show":  {Titles: matchedTitlesByKind["show"]},
	}
	totalListed := 0
	for countRows.Next() {
		var rawKind string
		var total, matchedEntries int
		if err := countRows.Scan(&rawKind, &total, &matchedEntries); err != nil {
			return err
		}
		mediaType := "movie"
		if rawKind == "series" {
			mediaType = "show"
		}
		entry := kindCounts[mediaType]
		entry.Listed += total
		entry.Matched += matchedEntries
		entry.Unmatched += total - matchedEntries
		kindCounts[mediaType] = entry
		totalListed += total
	}
	if err := countRows.Err(); err != nil {
		return err
	}
	_ = countRows.Close()

	refreshed := int64(0)
	kindCountsJSON := ""
	if src.Updated > 0 || totalListed > 0 || len(keys) > 0 {
		refreshed = time.Now().Unix()
		if raw, err := json.Marshal(kindCounts); err == nil {
			kindCountsJSON = string(raw)
		}
	}

	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	tx, err := a.db.BeginTx(writeCtx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	key := core.CatalogueSourceStorageKey(id)
	inserted, deleted, err := syncCatalogueMemberKeys(writeCtx, tx, key, keys)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(writeCtx, `INSERT INTO libraries_catalogue_state(source_id,refreshed,item_count,last_error,listed,item_limit,kind_counts) VALUES(?,?,?,?,?,0,?)
		ON CONFLICT(source_id) DO UPDATE SET refreshed=excluded.refreshed,item_count=excluded.item_count,last_error=excluded.last_error,listed=excluded.listed,item_limit=0,kind_counts=excluded.kind_counts`,
		key, refreshed, len(keys), src.Error, totalListed, kindCountsJSON); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if (inserted > 0 || deleted > 0) && a.catalog != nil {
		a.catalog.CatalogueSourcesChanged()
	}
	return nil
}

// syncCatalogueMemberKeys incrementally reconciles libraries_catalogue_members
// for sourceID, deleting removed keys and inserting newly added keys in chunks
// without rewriting unchanged rows.
func syncCatalogueMemberKeys(ctx context.Context, tx *sql.Tx, sourceID string, keys []core.RatingKey) (inserted int, deleted int, err error) {
	rows, err := tx.QueryContext(ctx, `SELECT key FROM libraries_catalogue_members WHERE source_id=?`, sourceID)
	if err != nil {
		return 0, 0, err
	}
	existing := make(map[core.RatingKey]struct{})
	for rows.Next() {
		var k core.RatingKey
		if err := rows.Scan(&k); err != nil {
			_ = rows.Close()
			return 0, 0, err
		}
		existing[k] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return 0, 0, err
	}
	_ = rows.Close()

	desired := make(map[core.RatingKey]struct{}, len(keys))
	var toInsert []core.RatingKey
	for _, k := range keys {
		if k == 0 {
			continue
		}
		if _, seen := desired[k]; seen {
			continue
		}
		desired[k] = struct{}{}
		if _, ok := existing[k]; !ok {
			toInsert = append(toInsert, k)
		}
	}
	var toDelete []core.RatingKey
	for k := range existing {
		if _, ok := desired[k]; !ok {
			toDelete = append(toDelete, k)
		}
	}

	const batchSize = 200
	for batch := range slices.Chunk(toDelete, batchSize) {
		var b strings.Builder
		b.WriteString(`DELETE FROM libraries_catalogue_members WHERE source_id=? AND key IN (`)
		args := make([]any, 0, len(batch)+1)
		args = append(args, sourceID)
		for i, k := range batch {
			if i > 0 {
				b.WriteByte(',')
			}
			b.WriteByte('?')
			args = append(args, int64(k))
		}
		b.WriteByte(')')
		if _, err := tx.ExecContext(ctx, b.String(), args...); err != nil {
			return 0, 0, err
		}
	}
	for batch := range slices.Chunk(toInsert, batchSize) {
		var b strings.Builder
		b.WriteString(`INSERT INTO libraries_catalogue_members(source_id,key) VALUES `)
		args := make([]any, 0, len(batch)*2)
		for i, k := range batch {
			if i > 0 {
				b.WriteByte(',')
			}
			b.WriteString("(?,?)")
			args = append(args, sourceID, int64(k))
		}
		b.WriteString(` ON CONFLICT DO NOTHING`)
		if _, err := tx.ExecContext(ctx, b.String(), args...); err != nil {
			return 0, 0, err
		}
	}
	return len(toInsert), len(toDelete), nil
}

func (a *App) startIPTVVODRefresh(id, providerID string) {
	if a == nil || a.livetv == nil || providerID == "" {
		return
	}
	a.background.Start(func(parent context.Context) {
		bgCtx, cancel := context.WithTimeout(parent, 10*time.Minute)
		defer cancel()
		err := a.livetv.RefreshVOD(bgCtx, providerID)
		if errors.Is(err, livetv.ErrProviderBusy) || bgCtx.Err() != nil {
			return
		}
		_ = a.syncIPTVCatalogue(bgCtx, id, providerID)
		if a.streamRT != nil {
			_ = a.streamRT.Publish(context.Background(), admin.StreamLiveTVChanged, nil)
		}
	})
}

func (a *App) refreshIPTVVODIfStale(ctx context.Context, id, providerID string) {
	if a == nil || a.livetv == nil || providerID == "" {
		return
	}
	src, found, err := a.iptvVODSource(ctx, providerID)
	if err != nil || !found || !src.Enabled || !src.Stale {
		return
	}
	a.startIPTVVODRefresh(id, providerID)
}

func (a *App) syncIPTVCatalogueSourcesNow(ctx context.Context, ids []string) {
	seen := map[string]bool{}
	for _, id := range ids {
		if seen[id] {
			continue
		}
		providerID, ok := core.IPTVCatalogueProviderID(id)
		if !ok {
			continue
		}
		seen[id] = true
		_ = a.syncIPTVCatalogue(ctx, id, providerID)
		a.refreshIPTVVODIfStale(ctx, id, providerID)
	}
}

func (a *App) onIPTVVODSourceChanged(providerID string, refreshIfStale bool) {
	if a == nil || a.db == nil || providerID == "" {
		return
	}
	id := core.IPTVCatalogueSource(providerID)
	a.background.Start(func(parent context.Context) {
		ctx, cancel := context.WithTimeout(parent, 30*time.Second)
		defer cancel()
		_ = a.syncIPTVCatalogue(ctx, id, providerID)
		if a.streamRT != nil {
			_ = a.streamRT.Publish(context.Background(), admin.StreamLiveTVChanged, nil)
		}
		if refreshIfStale {
			a.refreshIPTVVODIfStale(ctx, id, providerID)
		}
	})
}

func (a *App) triggerIPTVSync(ctx context.Context, id string) error {
	ref, err := a.resolveCatalogueSource(ctx, id)
	if err != nil {
		return err
	}
	if err := a.syncIPTVCatalogue(ctx, id, ref.iptvProvider); err != nil {
		return err
	}
	a.startIPTVVODRefresh(id, ref.iptvProvider)
	return nil
}

func (a *App) requestIPTVSync(w http.ResponseWriter, r *http.Request, id string) {
	if _, err := a.resolveCatalogueSource(r.Context(), id); err != nil {
		libError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := a.triggerIPTVSync(r.Context(), id); err != nil {
		libError(w, http.StatusBadGateway, err.Error())
		return
	}
	libJSON(w, http.StatusAccepted, map[string]bool{"running": true})
}
