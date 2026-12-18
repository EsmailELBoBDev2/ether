package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/braedonsaunders/ether/internal/clusterconfig"
	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

type arrServer struct {
	Kind string `json:"kind"`
	URL  string `json:"url"`
}

func arrServerAt(kind, url string) arrServer {
	return arrServer{kind, strings.TrimRight(strings.TrimSpace(url), "/")}
}

func replacementArrSource(previous arrServer, current []config.ArrIntegration) string {
	var replacement string
	for _, row := range current {
		if previous.URL == "" || arrServerAt(row.Kind, row.URL) != previous {
			continue
		}
		if replacement != "" {
			return ""
		}
		replacement = core.ArrCatalogueSourcePrefix + row.ID
	}
	return replacement
}

// Serialize connection removal, startup repair and library creation across
// nodes. The first write also acquires SQLite's writer lock.
func lockArrLibrarySources(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO libraries_state(k,v) VALUES('arr-library-sources','1')
		ON CONFLICT(k) DO UPDATE SET v=excluded.v`)
	return err
}

func (a *App) checkArrSettingsVersion(ctx context.Context, tx *sql.Tx, expected int64) error {
	if !a.clustered() {
		return nil
	}
	current, err := clusterconfig.NewShared(a.db).LockSharedVersion(ctx, tx)
	if err == nil && current != expected {
		return config.ErrSharedConflict
	}
	return err
}

// Include deleted libraries so restoring one cannot revive a broken source.
func rewriteArrLibrarySources(ctx context.Context, tx *sql.Tx, dialect store.Dialect, rewrite func(string) (string, error)) error {
	rows, err := tx.QueryContext(ctx, `SELECT id,sources FROM libraries WHERE sources LIKE '%"arr:%' ORDER BY id`+store.ForUpdate(dialect))
	if err != nil {
		return err
	}
	type librarySources struct {
		id  int64
		raw string
	}
	var libraries []librarySources
	for rows.Next() {
		var lib librarySources
		if err := rows.Scan(&lib.id, &lib.raw); err != nil {
			rows.Close()
			return err
		}
		libraries = append(libraries, lib)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, lib := range libraries {
		var current []string
		if err := json.Unmarshal([]byte(lib.raw), &current); err != nil {
			return err
		}
		next := make([]string, 0, len(current))
		changed := false
		for _, source := range current {
			if !core.IsArrCatalogueSource(source) {
				next = append(next, source)
				continue
			}
			replacement, err := rewrite(source)
			if err != nil {
				return err
			}
			changed = changed || replacement != source
			if replacement == source || replacement != "" &&
				!slices.Contains(current, replacement) && !slices.Contains(next, replacement) {
				next = append(next, replacement)
			}
		}
		if !changed {
			continue
		}
		raw, err := json.Marshal(next)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE libraries SET sources=?,updated_at=? WHERE id=?`, string(raw), time.Now().Unix(), lib.id); err != nil {
			return err
		}
	}
	return nil
}

const arrServerStatePrefix = "arr-library-server:"

func recordArrServer(ctx context.Context, tx *sql.Tx, row config.ArrIntegration) error {
	raw, err := json.Marshal(arrServerAt(row.Kind, row.URL))
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO libraries_state(k,v) VALUES(?,?)
		ON CONFLICT(k) DO UPDATE SET v=excluded.v WHERE libraries_state.v<>excluded.v`, arrServerStatePrefix+row.ID, string(raw))
	return err
}

func (a *App) migrateArrLibrarySources(ctx context.Context) error {
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := lockArrLibrarySources(ctx, tx); err != nil {
		return err
	}
	version := a.cfg.SharedVersion()
	current := a.cfg.Read().ArrIntegrations
	if err := a.checkArrSettingsVersion(ctx, tx, version); err != nil {
		return err
	}
	marker, err := tx.ExecContext(ctx, `INSERT INTO libraries_state(k,v)
		VALUES('arr-library-sources-migrated','1') ON CONFLICT(k) DO NOTHING`)
	if err != nil {
		return err
	}
	migrated, err := marker.RowsAffected()
	if err != nil {
		return err
	}
	// Check after loading restored settings and operator declarations. Only
	// the first pass needs to infer the old identity from sync snapshots.
	repairs := make(map[string]string)
	err = rewriteArrLibrarySources(ctx, tx, store.DialectOf(a.db), func(source string) (string, error) {
		id := strings.TrimPrefix(source, core.ArrCatalogueSourcePrefix)
		if slices.ContainsFunc(current, func(row config.ArrIntegration) bool { return row.ID == id }) {
			return source, nil
		}
		if replacement, ok := repairs[source]; ok {
			return replacement, nil
		}
		previous, err := previousArrServer(ctx, tx, source, id, migrated != 0)
		if err != nil {
			return "", err
		}
		repairs[source] = replacementArrSource(previous, current)
		return repairs[source], nil
	})
	if err != nil {
		return err
	}
	for _, row := range current {
		if err := recordArrServer(ctx, tx, row); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func previousArrServer(ctx context.Context, tx *sql.Tx, source, id string, useSnapshots bool) (arrServer, error) {
	var previous arrServer
	var raw string
	err := tx.QueryRowContext(ctx, `SELECT v FROM libraries_state WHERE k=?`, arrServerStatePrefix+id).Scan(&raw)
	if err == nil {
		err = json.Unmarshal([]byte(raw), &previous)
		return previous, err
	}
	if err != sql.ErrNoRows {
		return previous, err
	}
	if !useSnapshots {
		return previous, nil
	}

	var kind, url string
	err = tx.QueryRowContext(ctx, `SELECT kind,arr_url FROM arr_reported_roots WHERE connection_id=?`, id).Scan(&kind, &url)
	if err == nil {
		return arrServerAt(kind, url), nil
	}
	if err != sql.ErrNoRows {
		return arrServer{}, err
	}

	// Catalogue snapshots also remember the server URL. Accept them only
	// when all stored titles identify one server and one content kind.
	var firstURL, lastURL sql.NullString
	var firstKey, lastKey sql.NullInt64
	err = tx.QueryRowContext(ctx, `SELECT MIN(arr_url),MAX(arr_url),MIN(key),MAX(key) FROM arr_titles WHERE source_id=?`, source).
		Scan(&firstURL, &lastURL, &firstKey, &lastKey)
	if err != nil {
		return arrServer{}, err
	}
	firstKind, lastKind := core.RatingKey(firstKey.Int64).Kind(), core.RatingKey(lastKey.Int64).Kind()
	if firstURL != lastURL || !firstKey.Valid || firstKind != lastKind {
		return arrServer{}, nil
	}
	switch firstKind {
	case core.KindMovie:
		return arrServerAt("radarr", firstURL.String), nil
	case core.KindShow:
		return arrServerAt("sonarr", firstURL.String), nil
	default:
		return arrServer{}, nil
	}
}
