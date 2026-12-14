package clusterconfig

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/dburl"
	"github.com/braedonsaunders/ether/internal/store"
	"github.com/jackc/pgx/v5/pgconn"
)

// SetupRequest carries secrets only in memory until the stopped server applies it.
type SetupRequest struct {
	Mode        string `json:"mode"`
	DatabaseURL string `json:"databaseUrl"`
	Token       string `json:"token"`
	Replace     bool   `json:"replace"`
}

func (s SetupRequest) URL() string {
	if s.DatabaseURL != "" {
		return s.DatabaseURL
	}
	t, _ := ParseJoinToken(s.Token)
	return t.DatabaseURL
}

func (s SetupRequest) Validate() error {
	if s.Mode != "create" && s.Mode != "join" {
		return errors.New("choose create or join")
	}
	if s.Mode == "join" {
		if _, err := ParseJoinToken(s.Token); err != nil {
			return err
		}
	}
	if !dburl.IsPostgres(s.URL()) {
		return errors.New("enter a PostgreSQL connection URL")
	}
	return nil
}

var (
	errSetupConnect     = errors.New("Ether could not reach PostgreSQL. Check the host, port, and database encryption settings from the machine running Ether.")
	errSetupAuth        = errors.New("PostgreSQL rejected the login. Check the database user and password.")
	errSetupDatabase    = errors.New("PostgreSQL could not find that database. Check the database name.")
	errSetupReadOnly    = errors.New("This PostgreSQL connection is read-only. Use the database server that accepts writes.")
	errSetupSchema      = errors.New("The PostgreSQL user cannot create tables in the selected schema. Give the database user permission to use and create in that schema.")
	errSetupExtension   = errors.New("Ether needs the pg_trgm extension. Ask your PostgreSQL administrator to install it in this database and make it visible to the database user.")
	errSetupMigration   = errors.New("Ether could not prepare the PostgreSQL database. Check the PostgreSQL logs for the failed update before trying again.")
	errSetupSource      = errors.New("Ether could not open its SQLite database to copy your data. Check the data folder and the Ether logs.")
	errSetupCopy        = errors.New("Ether could not copy your data to PostgreSQL. Check the Ether logs, then use a fresh empty database to try again.")
	errSetupCopyTimeout = errors.New("Copying data to PostgreSQL took too long. Check for slow storage or another connection blocking writes, then try with a fresh empty database.")
	errSetupSettings    = errors.New("Ether could not save the cluster settings. Check the Ether logs and the database connection before trying again.")
	errSetupSave        = errors.New("Ether could not save the PostgreSQL connection in its data folder. Check that the folder is writable and has free space.")
	ErrSetupLocalRead   = errors.New("Ether could not read the settings or credential key in its data folder. Check that both files are readable.")
)

// setupStage keeps the diagnostic for logs and a safe, actionable message for the console.
func setupStage(stage, cause error) error {
	return fmt.Errorf("%w: %w", stage, cause)
}

func setupPostgresError(err, fallback error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch pgErr.Code {
		case "28000", "28P01":
			return setupStage(errSetupAuth, err)
		case "3D000":
			return setupStage(errSetupDatabase, err)
		case "25006":
			return setupStage(errSetupReadOnly, err)
		}
	}
	return setupStage(fallback, err)
}

// CheckSetup checks connectivity and eligibility without migrations, writes or
// consuming a join token. Apply repeats the authoritative checks after shutdown.
func CheckSetup(ctx context.Context, s SetupRequest) error {
	if err := s.Validate(); err != nil {
		return err
	}
	db, err := sql.Open(store.PostgresDriverName, s.URL())
	if err != nil {
		return errors.New("invalid PostgreSQL connection details")
	}
	defer db.Close()
	if err := db.PingContext(ctx); err != nil {
		return errors.New(SetupError(setupPostgresError(err, errSetupConnect)))
	}
	var version string
	if err := db.QueryRowContext(ctx, `SHOW server_version_num`).Scan(&version); err != nil {
		return errors.New("could not read the PostgreSQL version")
	}
	v, _ := strconv.Atoi(version)
	if v < 140000 {
		return errors.New("PostgreSQL 14 or newer is required")
	}
	var tables int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM pg_catalog.pg_class WHERE relnamespace = to_regnamespace(current_schema()) AND relkind IN ('r', 'p', 'v', 'm', 'f', 'S')`).Scan(&tables); err != nil {
		return errors.New("could not inspect the database schema")
	}
	if s.Mode == "create" {
		if tables != 0 {
			return errors.New("the database schema is not empty; choose an empty database or join its existing cluster")
		}
		return checkCreatePermissions(ctx, db)
	}
	if tables == 0 {
		return errors.New("this database has no Ether cluster; create the cluster on the first server")
	}
	tok, _ := ParseJoinToken(s.Token)
	return checkJoin(ctx, db, tok, time.Now())
}

func checkCreatePermissions(ctx context.Context, db *sql.DB) error {
	var writable, schema, extensionVisible, extensionInstallable bool
	if err := db.QueryRowContext(ctx, `SELECT
		current_setting('transaction_read_only') = 'off',
		COALESCE(has_schema_privilege(current_schema(), 'USAGE') AND has_schema_privilege(current_schema(), 'CREATE'), false),
		EXISTS (SELECT 1 FROM pg_opclass WHERE opcname = 'gin_trgm_ops' AND pg_opclass_is_visible(oid)),
		EXISTS (SELECT 1 FROM pg_available_extensions WHERE name = 'pg_trgm' AND installed_version IS NULL)
			AND has_database_privilege(current_database(), 'CREATE')`).Scan(
		&writable, &schema, &extensionVisible, &extensionInstallable); err != nil {
		return errors.New("could not check what the PostgreSQL user is allowed to change")
	}
	switch {
	case !writable:
		return errSetupReadOnly
	case !schema:
		return errSetupSchema
	case !extensionVisible && !extensionInstallable:
		return errSetupExtension
	default:
		return nil
	}
}

func checkJoin(ctx context.Context, db *sql.DB, tok JoinToken, now time.Time) error {
	doc, found, err := NewShared(db).LoadShared(ctx)
	if err != nil || !found {
		return errors.New("could not read the cluster settings from this database")
	}
	if config.KeyFingerprint(tok.Key) != doc.KeyFingerprint {
		return ErrTokenInvalid
	}
	var hash string
	var expires, used int64
	if err := db.QueryRowContext(ctx, `SELECT secret_hash, expires_at, used_at FROM clusterconfig_join_tokens WHERE id=?`, tok.ID).Scan(&hash, &expires, &used); err != nil {
		return ErrTokenInvalid
	}
	if subtle.ConstantTimeCompare([]byte(hash), []byte(secretHash(tok.ID, tok.Secret))) != 1 {
		return ErrTokenInvalid
	}
	if used != 0 {
		return ErrTokenUsed
	}
	if now.Unix() >= expires {
		return ErrTokenExpired
	}
	return nil
}

// SetupError never includes connection strings or join-token material.
func SetupError(err error) string {
	if err == nil {
		return ""
	}
	for _, known := range []error{ErrTokenInvalid, ErrTokenUsed, ErrTokenExpired, store.ErrNotEmpty, config.ErrKeyMismatch,
		errSetupConnect, errSetupAuth, errSetupDatabase, errSetupReadOnly, errSetupSchema,
		errSetupExtension, errSetupMigration, errSetupSource, errSetupCopyTimeout, errSetupCopy,
		errSetupSettings, errSetupSave, ErrSetupLocalRead} {
		if errors.Is(err, known) {
			return known.Error()
		}
	}
	if strings.Contains(err.Error(), "already holds an Ether cluster") {
		return "This database already contains a cluster. Join it using a new token."
	}
	return "Cluster setup could not finish. The previous local settings were restored. Check the database connection and permissions, then try again with an empty database or a new join token."
}
