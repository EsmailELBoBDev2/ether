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
  revision BIGINT NOT NULL,
  library_revision BIGINT NOT NULL DEFAULT 0
);
INSERT INTO home_publish_revision (id, revision) VALUES (1, 0);
CREATE TABLE home_published (
  kind TEXT NOT NULL,
  scope TEXT NOT NULL,
  revision BIGINT NOT NULL,
  fetched_at BIGINT NOT NULL,
  document TEXT NOT NULL,
  viewer_id BIGINT NOT NULL DEFAULT 0,
  PRIMARY KEY (kind, scope)
);
CREATE INDEX home_published_viewer ON home_published(viewer_id) WHERE viewer_id > 0;
`)
	store.RegisterViewerTable("home_publish", "home_published", "viewer_id", store.ViewerMergeDrop)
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

func LibraryRevision(ctx context.Context, db *sql.DB) (uint64, error) {
	var revision uint64
	err := store.WorkDB(ctx, db).QueryRowContext(ctx, "SELECT library_revision FROM home_publish_revision WHERE id = 1").Scan(&revision)
	return revision, err
}

// LibraryChanged marks a committed library change without replacing any
// usable output. Every node will observe it when serving the next Home.
func LibraryChanged(ctx context.Context, db *sql.DB) error {
	_, err := store.WorkDB(ctx, db).ExecContext(ctx, `
UPDATE home_publish_revision
SET revision = revision + 1, library_revision = library_revision + 1 WHERE id = 1`)
	return err
}

func Read(ctx context.Context, db *sql.DB, kind, scope string, known uint64, dst any) (Stamp, error) {
	var stamp Stamp
	var at int64
	var document string
	err := store.WorkDB(ctx, db).QueryRowContext(ctx, `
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
	if err := decode(document, dst); err != nil {
		return Stamp{}, err
	}
	return stamp, nil
}

// ReadWithScope reads an aggregate and a viewer partition from one revision.
func ReadWithScope(ctx context.Context, db *sql.DB, kind, scope string, aggregate, viewer any) (Stamp, error) {
	var stamp Stamp
	var at int64
	var base, scoped string
	err := store.WorkDB(ctx, db).QueryRowContext(ctx, `
SELECT base.revision, base.fetched_at, base.document, COALESCE(scoped.document, '')
FROM home_published base
LEFT JOIN home_published scoped ON scoped.kind = base.kind AND scoped.scope = ? AND scoped.revision = base.revision
WHERE base.kind = ? AND base.scope = ''`, scope, kind).Scan(&stamp.Revision, &at, &base, &scoped)
	if errors.Is(err, sql.ErrNoRows) {
		return Stamp{}, nil
	}
	if err != nil {
		return Stamp{}, err
	}
	if err := decode(base, aggregate); err != nil {
		return Stamp{}, err
	}
	if scoped != "" {
		if err := decode(scoped, viewer); err != nil {
			return Stamp{}, err
		}
	}
	stamp.At = time.Unix(0, at)
	return stamp, nil
}

func decode(document string, dst any) error {
	raw, err := store.UnpackJSONText(document, decodedLimit)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, dst)
}

type Artifact struct {
	Kind, Scope string
	Value       any
	ViewerID    int64
}

func Publish(ctx context.Context, db *sql.DB, kind, scope string, at time.Time, value any) (uint64, error) {
	return PublishAll(ctx, db, at, Artifact{Kind: kind, Scope: scope, Value: value})
}

func PublishAll(ctx context.Context, db *sql.DB, at time.Time, artifacts ...Artifact) (uint64, error) {
	return publish(ctx, db, "", at, artifacts)
}

// ReplaceKind atomically replaces an aggregate and all of its indexed
// partitions so a viewer who dropped out of the aggregate has no old data.
func ReplaceKind(ctx context.Context, db *sql.DB, kind string, at time.Time, artifacts ...Artifact) (uint64, error) {
	return publish(ctx, db, kind, at, artifacts)
}

func publish(ctx context.Context, db *sql.DB, replaceKind string, at time.Time, artifacts []Artifact) (uint64, error) {
	documents := make([]string, len(artifacts))
	for i, artifact := range artifacts {
		raw, err := json.Marshal(artifact.Value)
		if err != nil {
			return 0, err
		}
		documents[i] = store.PackJSONText(raw, storedLimit, decodedLimit)
		if documents[i] == "" {
			return 0, fmt.Errorf("Home output %s exceeds storage limit", artifact.Kind)
		}
	}
	tx, err := store.WorkDB(ctx, db).BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var revision uint64
	if err := tx.QueryRowContext(ctx, `
UPDATE home_publish_revision SET revision = revision + 1 WHERE id = 1 RETURNING revision`).Scan(&revision); err != nil {
		return 0, err
	}
	if replaceKind != "" {
		if _, err := tx.ExecContext(ctx, "DELETE FROM home_published WHERE kind = ?", replaceKind); err != nil {
			return 0, err
		}
	}
	for i, artifact := range artifacts {
		if _, err := tx.ExecContext(ctx, `
INSERT INTO home_published (kind, scope, revision, fetched_at, document, viewer_id) VALUES (?, ?, ?, ?, ?, ?)
ON CONFLICT (kind, scope) DO UPDATE SET
revision = excluded.revision, fetched_at = excluded.fetched_at, document = excluded.document,
viewer_id = excluded.viewer_id`,
			artifact.Kind, artifact.Scope, revision, at.UnixNano(), documents[i], artifact.ViewerID); err != nil {
			return 0, err
		}
	}
	return revision, tx.Commit()
}
