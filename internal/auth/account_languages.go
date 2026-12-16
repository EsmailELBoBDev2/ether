package auth

import (
	"context"
	"database/sql"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/langtag"
	"github.com/braedonsaunders/ether/internal/store"
	_ "github.com/braedonsaunders/ether/internal/trackprefs" // registers the default rules table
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
	if _, err := tx.ExecContext(ctx, accountLanguageSchema); err != nil {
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
func SetAccountLanguageFallback(ctx context.Context, db *sql.DB, language string) error {
	languages := fallbackLanguageJSON(language)
	_, err := db.ExecContext(ctx, `UPDATE auth_language_fallback SET languages=? WHERE id=1 AND languages<>?`, languages, languages)
	return err
}

// InsertAccountSQL is the common account insertion statement. The caller owns
// conflict policy, membership checks, and any accompanying identity writes.
func InsertAccountSQL(columns, values, suffix string) string {
	return `INSERT INTO auth_users (audio_languages, subtitle_languages, inherits_languages, ` + columns + `)
		SELECT defaults.audio, defaults.subtitles, 1, ` + values + ` FROM auth_language_defaults defaults
		WHERE TRUE ` + suffix
}
