package newznab

import (
	"bytes"
	"context"
	"errors"
	"sync"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/nzb"
	"github.com/braedonsaunders/ether/internal/vault"
)

// Unplayable NZBs are kept in the vault from a small background queue, so
// keeping them never delays the caller. A full queue drops the document: it
// is then simply not kept, as before.
const (
	rejectedQueueLimit = 16
	rejectedQueueBytes = 32 << 20
)

type rejectedKeeper struct {
	mu      sync.Mutex
	queue   []rejectedJob
	bytes   int
	idle    chan struct{} // open while the writer runs
	closed  bool
	dropped int
}

type rejectedJob struct {
	ctx context.Context
	req vault.PutRequest
}

// unplayable reports a store refusal the vault can keep as a rejected record.
func unplayable(err error) bool {
	return errors.Is(err, core.ErrNotMediaFile) || errors.Is(err, nzb.ErrTooManyMissingPieces)
}

func (c *Client) keepRejected(ctx context.Context, req vault.PutRequest) {
	k := &c.rejected
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.closed || len(k.queue) >= rejectedQueueLimit || k.bytes+len(req.NZB) > rejectedQueueBytes {
		k.dropped++
		return
	}
	req.NZB, req.KeepRejected = bytes.Clone(req.NZB), true
	// The keep is not the caller's work: it carries none of the caller's
	// context (deadline, accounting or statement counters), only the record
	// of the download it settles.
	k.queue = append(k.queue, rejectedJob{ctx: withFetchRecord(context.Background(), fetchRecordFrom(ctx)), req: req})
	k.bytes += len(req.NZB)
	if k.idle == nil {
		k.idle = make(chan struct{})
		go c.writeRejected(k.idle)
	}
}

func (c *Client) writeRejected(idle chan struct{}) {
	k := &c.rejected
	for {
		k.mu.Lock()
		if len(k.queue) == 0 {
			k.idle = nil
			close(idle)
			k.mu.Unlock()
			return
		}
		job := k.queue[0]
		k.queue = k.queue[1:]
		k.bytes -= len(job.req.NZB)
		k.mu.Unlock()
		ctx, cancel := context.WithTimeout(job.ctx, 30*time.Second)
		key, err := c.vault.Put(ctx, job.req)
		cancel()
		c.settleFetchRecord(job.ctx, key, err)
		if rejected := (*vault.RejectedError)(nil); errors.As(err, &rejected) {
			c.log.Info("kept unplayable indexer release in vault", "reason", rejected.Reason)
		}
	}
}

// closeRejected stops taking documents and waits for the queue until the
// deadline.
func (c *Client) closeRejected(deadline <-chan time.Time) {
	k := &c.rejected
	k.mu.Lock()
	k.closed = true
	idle := k.idle
	k.mu.Unlock()
	if idle != nil {
		select {
		case <-idle:
		case <-deadline:
		}
	}
}
