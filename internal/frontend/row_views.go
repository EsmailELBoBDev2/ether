package frontend

import (
	"context"
	"time"
)

type rowSnapshotReader interface {
	SnapshotRows(context.Context, RowRequest) ([]Row, error)
}

// ReadRowSnapshot reads authorized rows without issuing interaction receipts
// when the host supports snapshots. Otherwise it uses the standard row read.
func ReadRowSnapshot(ctx context.Context, experience Experience, req RowRequest) ([]Row, error) {
	if reader, ok := experience.(rowSnapshotReader); ok {
		return reader.SnapshotRows(ctx, req)
	}
	return experience.Rows(ctx, req)
}

// RowView identifies one server-owned, viewer/device/surface-scoped visit.
// ID binds one immutable snapshot and changes on refresh.
type RowView struct {
	// ExpiresAt bounds caching of this immutable visit. Zero means unknown.
	ExpiresAt time.Time
	ID        string
	// Key is the row's identity across visits: the experience row id
	// (Row.ID, e.g. "home.continue"), which stays put when ID is re-minted.
	Key         string
	Title, Kind string
	Purpose     RowPurpose
	Layout      RowLayout
	Rank        int
}

type RowViewRequest struct {
	Viewer    *Viewer
	Device    Device
	Protocol  Protocol
	Placement Placement
	ViewID    string
	Tab       string
	Item      RatingKey
	// Refresh starts new snapshots and invalidates earlier page generations.
	Refresh bool
}

type RowViewPageRequest struct {
	Viewer        *Viewer
	Device        Device
	Protocol      Protocol
	ID            string
	Offset, Limit int
	Kinds         []RowEntryKind
}

// RowViewDescription carries the presentation and placement of an authorized snapshot.
type RowViewDescription struct {
	RowView
	Collection  RatingKey
	Placement   Placement
	ViewID, Tab string
	Item        RatingKey
}

type RowViewPage struct {
	Description *RowViewDescription
	// ExpiresAt is the earliest expiry of the visit and its page receipts.
	ExpiresAt        time.Time
	RankedTop10      bool
	Entries          []RowEntry
	ImpressionHandle string
	Total            int
	TotalExact       bool
	More             bool
	// Truncated means the snapshot is a bounded prefix of the source row.
	// More only indicates entries available in this snapshot.
	Truncated bool
}

// RowViews is optional; IDs are not credentials. Implementations
// must reauthorize each call and issue page-scoped interaction handles.
type RowViews interface {
	ListRowViews(context.Context, RowViewRequest) ([]RowView, error)
	ResolveRowView(context.Context, RowViewPageRequest) (RowViewPage, error)
}

// RowViewPages resolves one bounded group of pages in request order. Every
// page belongs to the same viewer/device/surface; admission remains atomic.
type RowViewPages interface {
	ResolveRowViews(context.Context, []RowViewPageRequest) ([]RowViewPage, error)
}

// RowViewValidator rechecks a bounded set of published visits without
// creating new snapshots or issuing interaction handles.
type RowViewValidator interface {
	ValidateRowViews(context.Context, []RowViewPageRequest) error
}
