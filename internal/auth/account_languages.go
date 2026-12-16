package auth

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/langtag"
	"github.com/braedonsaunders/ether/internal/store"
	"github.com/braedonsaunders/ether/internal/trackprefs"
)

const accountLanguageSchema = `
ALTER TABLE auth_users ADD COLUMN inherits_languages INTEGER NOT NULL DEFAULT 0;
CREATE TABLE auth_language_fallback (id INTEGER PRIMARY KEY, languages TEXT NOT NULL);
`

func init() {
	store.RegisterAfter("auth", "trackprefs")
	store.Register("auth", 14, accountLanguageSchema)
	store.RegisterSQLiteApply("auth", 14, func(ctx context.Context, tx *sql.Tx) error {
		return migrateAccountLanguages(ctx, tx, `
SELECT COALESCE(NULLIF(json_extract(rules, '$.audioLanguages'), '[]'), languages) AS audio,
       COALESCE(NULLIF(json_extract(rules, '$.subtitleLanguages'), '[]'), languages) AS subtitles
FROM auth_language_fallback LEFT JOIN trackprefs_rules ON user_id=0 WHERE id=1`)
	})
	store.RegisterPostgresApply("auth", 14, func(ctx context.Context, tx *sql.Tx) error {
		return migrateAccountLanguages(ctx, tx, `
SELECT COALESCE(NULLIF(NULLIF(CAST(CAST(rules AS JSONB)->'audioLanguages' AS TEXT), '[]'), 'null'), languages) AS audio,
       COALESCE(NULLIF(NULLIF(CAST(CAST(rules AS JSONB)->'subtitleLanguages' AS TEXT), '[]'), 'null'), languages) AS subtitles
FROM auth_language_fallback LEFT JOIN trackprefs_rules ON user_id=0 WHERE id=1`)
	})
}

type migrationLanguageKey struct{}

// WithAccountLanguage supplies the catalogue language during database upgrades.
func WithAccountLanguage(ctx context.Context, language string) context.Context {
	return context.WithValue(ctx, migrationLanguageKey{}, language)
}

func fallbackLanguageJSON(language string) string {
	tag, ok := langtag.ParseBCP47(language)
	if !ok || tag.Primary == "und" {
		tag, _ = langtag.ParseBCP47(config.Defaults("").Catalog.Language)
	}
	return viewerLanguagesJSON([]string{tag.Primary})
}

func migrateAccountLanguages(ctx context.Context, tx *sql.Tx, defaultsQuery string) error {
	if _, err := tx.ExecContext(ctx, `ALTER TABLE auth_users ADD COLUMN inherits_languages INTEGER NOT NULL DEFAULT 0`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `CREATE TABLE auth_language_fallback (id INTEGER PRIMARY KEY, languages TEXT NOT NULL)`); err != nil {
		return err
	}
	language, _ := ctx.Value(migrationLanguageKey{}).(string)
	if _, err := tx.ExecContext(ctx, `INSERT INTO auth_language_fallback(id,languages) VALUES(1,?)`, fallbackLanguageJSON(language)); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `CREATE VIEW auth_language_defaults AS `+defaultsQuery); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE auth_users SET inherits_languages=1,
		audio_languages=(SELECT audio FROM auth_language_defaults),
		subtitle_languages=(SELECT subtitles FROM auth_language_defaults)
		WHERE audio_languages='[]' AND subtitle_languages='[]'
		AND NOT EXISTS (SELECT 1 FROM trackprefs_rules WHERE user_id=auth_users.id)`)
	return err
}

// SetAccountLanguageFallback also handles stores opened before shared catalogue
// settings were available, such as a node joining an existing cluster.
func SetAccountLanguageFallback(ctx context.Context, db *sql.DB, language string) (bool, error) {
	languages := fallbackLanguageJSON(language)
	res, err := db.ExecContext(ctx, `UPDATE auth_language_fallback SET languages=? WHERE id=1 AND languages<>?`, languages, languages)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n != 0, err
}

// InsertAccountSQL is the common account insertion statement. The caller owns
// conflict policy, membership checks, and any accompanying identity writes.
func InsertAccountSQL(columns, values, suffix string) string {
	return accountInsertPrefix(columns) + ` VALUES ((SELECT audio FROM auth_language_defaults),
		(SELECT subtitles FROM auth_language_defaults), 1, ` + values + `) ` + suffix
}

func accountInsertPrefix(columns string) string {
	return `INSERT INTO auth_users (audio_languages, subtitle_languages, inherits_languages, ` + columns + `)`
}

// SyncTrackLanguages mirrors the current saved lists. Read the rule under the
// viewer lock so delayed save or reset callbacks cannot restore older lists.
func (s *Service) SyncTrackLanguages(ctx context.Context, user int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE auth_users SET updated_at=updated_at WHERE id=? AND active=1`, user); err != nil {
		return err
	}
	var raw string
	err = tx.QueryRowContext(ctx, `SELECT rules FROM trackprefs_rules WHERE user_id=?`, user).Scan(&raw)
	var changed bool
	switch {
	case errors.Is(err, sql.ErrNoRows):
		result, err := tx.ExecContext(ctx, `UPDATE auth_users SET inherits_languages=1,
			audio_languages=(SELECT audio FROM auth_language_defaults),
			subtitle_languages=(SELECT subtitles FROM auth_language_defaults), updated_at=?
			WHERE id=? AND active=1 AND inherits_languages=0`, s.o.Now().Unix(), user)
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return err
		}
		changed = n != 0
	case err != nil:
		return err
	default:
		var rules trackprefs.Rules
		if err := json.Unmarshal([]byte(raw), &rules); err != nil {
			return err
		}
		changed, err = s.WriteTrackLanguages(ctx, tx, user, rules.AudioLanguages, rules.SubtitleLanguages)
		if err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if changed {
		return s.TrackLanguagesCommitted(context.WithoutCancel(ctx))
	}
	return nil
}

// PersonalAudioLanguages exposes the account's own audio layer to trackprefs.
// Inherited account mirrors would otherwise override frontend account layers.
func (s *Service) PersonalAudioLanguages(user int64) []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if r := s.users[user]; r != nil && r.Active && !r.inheritsLanguages {
		return append([]string(nil), r.AudioLanguages...)
	}
	return nil
}
