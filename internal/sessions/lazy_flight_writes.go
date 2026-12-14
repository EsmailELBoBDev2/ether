package sessions

import (
	"context"
	"errors"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/handles/capability"
)

type lazyFlightWrite struct {
	source, target capability.Header
	at             int64
	finished       bool
}

const localFlightClaim = "local-flight/"

func (b *Broker) beginLocalLazyFlight(id string, source, target capability.Header) (func(), error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed || b.sessions[id] == nil {
		return nil, core.ErrNotAvailable
	}
	if b.localLazyFlights == nil {
		b.localLazyFlights = make(map[string]capability.Header)
	}
	// Reserve room for the cleanup of every accepted transfer as well as
	// commands currently waiting for the database.
	if len(b.localLazyFlights)+b.lazyFlightWrites.Depth() >= sessionBarrierLimit {
		return nil, &capability.CapacityError{Scope: "server", Domain: "transfer"}
	}
	active := 0
	for _, h := range b.localLazyFlights {
		if h.ViewerID == target.ViewerID && h.Surface == target.Surface {
			active++
		}
	}
	if active >= transferViewerCap {
		return nil, &capability.CapacityError{Scope: "viewer", Domain: "transfer"}
	}
	write := lazyFlightWrite{source: source, target: target, at: b.deps.Now().UnixMilli()}
	if !b.lazyFlightWrites.Enqueue(target.Digest, write) {
		return nil, core.ErrNotAvailable
	}
	b.localLazyFlights[target.Digest] = target
	return func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		delete(b.localLazyFlights, target.Digest)
		write.finished = true
		if !b.lazyFlightWrites.Enqueue(target.Digest, write) && b.deps.OnEventError != nil {
			b.deps.OnEventError(errors.New("sessions: lazy flight finished after queue closed"))
		}
	}, nil
}

func (b *Broker) saveLazyFlight(ctx context.Context, id string, w lazyFlightWrite) error {
	db := b.deps.DB
	if !w.finished {
		// The capability issue is also queued. Its store row is a prerequisite
		// for the durable claim, while the request already validated the grant.
		if _, pending := b.lazyWrites.Pending(w.source.Digest); pending {
			return context.DeadlineExceeded
		}
		_, err := prepareFlightTransferClaim(ctx, db, w.source, w.target, w.at, localFlightClaim+id)
		return err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = capability.DropHeadersInTx(ctx, tx, w.target.HeaderScope, []string{id}); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM capability_claims WHERE namespace=? AND digest=? AND purpose=?`, w.source.Namespace, w.source.Digest, localFlightClaim+id); err != nil {
		return err
	}
	if w.source.Surface == "webdav" {
		if _, err = tx.ExecContext(ctx, `DELETE FROM capability_claims WHERE namespace=? AND digest=? AND purpose=?`, w.source.Namespace, w.source.Digest, webDAVFlightClaim(w.target)); err != nil {
			return err
		}
	}
	// A transfer's cleanup cannot release the retirement claim of another
	// response to the same URL. Cluster nodes use the synchronous path.
	if _, err = tx.ExecContext(ctx, `DELETE FROM capability_claims WHERE namespace=? AND digest=? AND purpose=?
AND NOT EXISTS (SELECT 1 FROM capability_claims WHERE namespace=? AND digest=? AND
(purpose LIKE 'local-flight/%' OR purpose LIKE 'webdav-flight/%'))`,
		w.source.Namespace, w.source.Digest, capability.RetirementOwnerClaim, w.source.Namespace, w.source.Digest); err != nil {
		return err
	}
	return tx.Commit()
}
