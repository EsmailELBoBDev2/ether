package newznab

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/lru"
	"github.com/braedonsaunders/ether/internal/vault"
)

// ErrEvictedForPlay refuses background work a release the vault's size cap
// evicted: only Play and kept titles download it again. Like every
// foreground-only answer it is never evidence that the release is bad, so
// callers defer instead of counting a failure, and a Play joining the
// refused fetch downloads it.
var ErrEvictedForPlay = fmt.Errorf("newznab: evicted release is downloaded again only for Play: %w", core.ErrForegroundOnly)

// knownRejectedLimit bounds the in-memory answers for releases the vault
// holds as rejected. Those answers never change (a rejected release is never
// downloaded again), so the cache only saves the lookup statement.
const knownRejectedLimit = 1024

type knownRejected struct {
	mu    sync.Mutex
	cache *lru.Cache[vault.Alias, vault.Known]
}

func (k *knownRejected) get(aliases []vault.Alias) (vault.Known, bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.cache != nil {
		for _, a := range aliases {
			if v, ok := k.cache.Get(a); ok {
				return v, true
			}
		}
	}
	return vault.Known{}, false
}

func (k *knownRejected) remember(aliases []vault.Alias, v vault.Known) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.cache == nil {
		k.cache = lru.New(lru.Options[vault.Alias, vault.Known]{MaxEntries: knownRejectedLimit})
	}
	for _, a := range aliases {
		k.cache.Add(a, v)
	}
}

// evictedRefetch marks a download made again because the size cap evicted
// the stored copy; the download record shows it.
type evictedRefetchKey struct{}

func withEvictedRefetchNote(ctx context.Context) context.Context {
	return context.WithValue(ctx, evictedRefetchKey{}, new(atomic.Bool))
}

func evictedRefetch(ctx context.Context) bool {
	note, _ := ctx.Value(evictedRefetchKey{}).(*atomic.Bool)
	return note != nil && note.Load()
}

func (c *Client) legacyNZBIDs(baseIDs []string) []string {
	ids := make([]string, len(baseIDs))
	for i, rid := range baseIDs {
		hash := sha256.Sum256([]byte(c.indexerID() + "\x00" + searchIdentity(c.Config()) + "\x00" + rid))
		ids[i] = hex.EncodeToString(hash[:])
	}
	return ids
}

// keptByAliases answers an indexer release from what the vault knows under
// any of its identities, in one statement: a stored copy is served; a
// rejected release gives the same answer its download gave, without
// downloading it again; a removed one stays refused; an evicted good one is
// downloaded again only for Play and kept titles. nil, nil means download.
func (c *Client) keptByAliases(ctx context.Context, known vault.AliasOutcomes, r core.Release, baseIDs []string, read func(vault.Key) ([]byte, error)) ([]byte, error) {
	legacy := c.legacyNZBIDs(baseIDs)
	aliases := make([]vault.Alias, 0, 8)
	for _, id := range c.nzbIdentities(r) {
		if id != "" {
			aliases = append(aliases, vault.Alias{Indexer: c.indexerID(), ID: id})
		}
	}
	for _, id := range legacy {
		aliases = append(aliases, vault.Alias{Indexer: vault.LegacyAliasIndexer, ID: id})
	}
	if k, ok := c.rejectedAnswers.get(aliases); ok {
		return c.rejectedAnswer(ctx, known, k)
	}
	for range 2 {
		k, found, err := known.ByAliases(ctx, aliases)
		if err != nil || !found {
			if err != nil {
				return nil, err
			}
			break
		}
		switch k.State {
		case vault.OutcomeLive:
			body, err := read(k.Key)
			if errors.Is(err, vault.ErrNotFound) {
				continue // evicted or removed since the lookup: look again
			}
			return body, err
		case vault.OutcomeRemoved:
			return nil, vault.ErrNotFound
		case vault.OutcomeRejected, vault.OutcomeRejectedEvicted:
			c.rejectedAnswers.remember(aliases, k)
			return c.rejectedAnswer(ctx, known, k)
		default: // evicted by the size cap
			if backgroundSearch(ctx) && !core.KeptBackground(ctx) {
				return nil, ErrEvictedForPlay
			}
			if note, _ := ctx.Value(evictedRefetchKey{}).(*atomic.Bool); note != nil {
				note.Store(true)
			}
			return nil, nil
		}
	}
	if c.legacyDir != nil {
		if dir := c.legacyDir(); dir != "" {
			for _, id := range legacy {
				if body, err := os.ReadFile(filepath.Join(dir, id+".nzb")); err == nil && len(body) > 0 {
					if err := c.keepNZB(ctx, r, body); errors.Is(err, core.ErrNotMediaFile) {
						return nil, err
					}
					return body, nil
				}
			}
		}
	}
	return nil, nil
}

// rejectedAnswer repeats a rejected download's answer: an executable is
// refused; a sparse document is served from the stored copy while it is
// kept, and is missing once the rejected cap dropped it.
func (c *Client) rejectedAnswer(ctx context.Context, known vault.AliasOutcomes, k vault.Known) ([]byte, error) {
	if k.Reason == vault.RejectExecutable {
		return nil, core.ErrNotMediaFile
	}
	if k.State == vault.OutcomeRejected {
		if rec, err := known.RejectedRecord(ctx, k.Key); err == nil && len(rec.XML) > 0 {
			return bytes.Clone(rec.XML), nil
		}
	}
	return nil, vault.ErrPayloadMissing
}
