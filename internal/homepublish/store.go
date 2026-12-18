// Package homepublish stores completed Home artifacts shared by all nodes.
package homepublish

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/braedonsaunders/ether/internal/store"
)

func init() {
	store.Register("home_publish", 1, `
CREATE TABLE home_publish_revision (
  id INTEGER PRIMARY KEY CHECK (id = 1),
  revision BIGINT NOT NULL
);
INSERT INTO home_publish_revision (id, revision) VALUES (1, 0);
CREATE TABLE home_published (
  kind TEXT NOT NULL,
  scope TEXT NOT NULL,
  revision BIGINT NOT NULL,
  fetched_at BIGINT NOT NULL,
  document TEXT NOT NULL,
  PRIMARY KEY (kind, scope)
);
`)
}

const storedLimit = 32 << 20
const decodedLimit = 96 << 20

type Stamp struct {
	Revision uint64
	At       time.Time
}

func Revision(ctx context.Context, db *sql.DB) (uint64, error) {
	var revision uint64
	err := db.QueryRowContext(ctx, "SELECT revision FROM home_publish_revision WHERE id = 1").Scan(&revision)
	return revision, err
}

func Read(ctx context.Context, db *sql.DB, kind, scope string, known uint64, dst any) (Stamp, error) {
	var stamp Stamp
	var at int64
	var document string
	err := db.QueryRowContext(ctx, `
SELECT revision, fetched_at, CASE WHEN revision = ? THEN '' ELSE document END
FROM home_published WHERE kind = ? AND scope = ?`, known, kind, scope).Scan(&stamp.Revision, &at, &document)
	if errors.Is(err, sql.ErrNoRows) {
		return Stamp{}, nil
	}
	if err != nil {
		return Stamp{}, err
	}
	stamp.At = time.Unix(0, at)
	if stamp.Revision == known {
		return stamp, nil
	}
	raw, err := store.UnpackJSONText(document, decodedLimit)
	if err != nil {
		return Stamp{}, err
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return Stamp{}, err
	}
	return stamp, nil
}

func Publish(ctx context.Context, db *sql.DB, kind, scope string, at time.Time, value any) (uint64, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return 0, err
	}
	document := store.PackJSONText(raw, storedLimit, decodedLimit)
	if document == "" {
		return 0, fmt.Errorf("Home output %s exceeds storage limit", kind)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var revision uint64
	if err := tx.QueryRowContext(ctx, `
UPDATE home_publish_revision SET revision = revision + 1 WHERE id = 1 RETURNING revision`).Scan(&revision); err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO home_published (kind, scope, revision, fetched_at, document) VALUES (?, ?, ?, ?, ?)
ON CONFLICT (kind, scope) DO UPDATE SET
revision = excluded.revision, fetched_at = excluded.fetched_at, document = excluded.document`,
		kind, scope, revision, at.UnixNano(), document); err != nil {
		return 0, err
	}
	return revision, tx.Commit()
}
