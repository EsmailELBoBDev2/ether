package store

import (
	"context"
	"database/sql"
)

var recordingShelfWrite func(context.Context, *sql.Tx, Dialect, int64, int64) error

// RegisterRecordingShelfWrite lets the plugin catalogue maintain derived
// shelf membership inside the transaction that owns recording preferences.
func RegisterRecordingShelfWrite(fn func(context.Context, *sql.Tx, Dialect, int64, int64) error) {
	recordingShelfWrite = fn
}

func MaintainRecordingShelves(ctx context.Context, tx *sql.Tx, dialect Dialect, viewer, library int64) error {
	if recordingShelfWrite == nil {
		return nil
	}
	return recordingShelfWrite(ctx, tx, dialect, viewer, library)
}
