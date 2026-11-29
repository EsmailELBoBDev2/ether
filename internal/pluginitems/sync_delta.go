package pluginitems

import (
	"context"
	"fmt"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

// Commit the ordered operations with their cursor. A failed guard or write
// rolls back the entire pass, including cascades and associated records.
func (s *Service) applyChangesWithDeletes(ctx context.Context, rec KindRecord, pages []core.KindChangePage, force bool, res *SyncResult) error {
	mu := s.kindLock(rec.PluginID, rec.KindKey)
	mu.Lock()
	defer mu.Unlock()
	if pending, err := s.pendingKindRebuild(ctx, rec.PluginID, rec.KindKey); err != nil {
		return err
	} else if pending != "" {
		return ErrKindRebuildPending
	}
	// Reload under the writer lock in case the declaration changed during fetch.
	kind, err := s.GetKind(ctx, rec.PluginID, rec.KindKey)
	if err != nil {
		return err
	}
	maxItems := s.MaxItemsFor(rec.PluginID)
	isSQLite := store.DialectOf(s.db) == store.SQLite
	leafLevels, levelCount := kind.Decl.LeafLevels(), len(kind.Decl.Levels)
	now := s.now().Unix()
	deleted := make(map[core.ItemRef]struct{})
	added := make(map[core.ItemRef]struct{})
	var upserts, deletes, droppedFields int
	// A mixed delta cannot release the writer between pages without exposing
	// partial state or allowing a retry to replay already committed deletes.
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	err = func() error {
		if err := lockFieldPresence(ctx, tx, !isSQLite, kind.LibraryID); err != nil {
			return err
		}
		total, err := countKindItems(ctx, tx, rec.PluginID, rec.KindKey)
		if err != nil {
			return err
		}
		var affected int
		for _, page := range pages {
			prepared, dropped, err := prepareUpsertItems(ctx, tx, kind, page.Upserts)
			if err != nil {
				return err
			}
			droppedFields += dropped
			for start := 0; start < len(prepared); start += MaxUpsertBatch {
				chunk := prepared[start:min(start+MaxUpsertBatch, len(prepared))]
				plan, err := prepareUpsertChunk(ctx, tx, kind, chunk, now, false, false)
				if err != nil {
					return err
				}
				for _, item := range chunk {
					ref := item.validated.Item.Ref
					if _, exists := plan.existing[ref]; !exists {
						added[ref] = struct{}{}
					}
				}
				if isSQLite {
					if err := planUpsertFTS(ctx, tx, kind.LibraryID, chunk, plan); err != nil {
						return err
					}
					if err := prepareTallyRepairs(ctx, tx, kind.LibraryID, kind.Decl, plan.fieldTally, plan.personTally); err != nil {
						return err
					}
				}
				if _, err := s.applyUpsertChunk(ctx, tx, kind, rec.PluginID, rec.KindKey, chunk, plan, maxItems, now, now, false, false, false); err != nil {
					return err
				}
			}
			upserts += len(page.Upserts)
			if len(page.Deletes) == 0 {
				continue
			}
			refs := make([]core.ItemRef, 0, len(page.Deletes))
			for _, id := range page.Deletes {
				refs = append(refs, core.NewItemRef(rec.PluginID, rec.KindKey, id))
			}
			targets, err := loadDeleteTargets(ctx, tx, isSQLite, refs, levelCount, leafLevels)
			if err != nil {
				return err
			}
			for ref := range targets {
				_, newItem := added[ref]
				_, alreadyDeleted := deleted[ref]
				if !newItem && !alreadyDeleted {
					affected++
				}
				deleted[ref] = struct{}{}
			}
			if exceedsDeleteGuard(total, affected, force) {
				return &DeleteGuardError{PluginID: rec.PluginID, KindKey: rec.KindKey, Source: "changes", Missing: affected, Total: total}
			}
			ordered := orderDeleteTargets(targets, levelCount)
			for start := 0; start < len(ordered); start += MaxUpsertBatch {
				chunk := ordered[start:min(start+MaxUpsertBatch, len(ordered))]
				plan, err := prepareDeleteChunk(ctx, tx, kind, chunk, leafLevels)
				if err != nil {
					return err
				}
				if isSQLite {
					if err := prepareTallyRepairs(ctx, tx, kind.LibraryID, kind.Decl, plan.fieldTally, plan.personTally); err != nil {
						return err
					}
				}
				if err := deleteTargetsTx(ctx, tx, kind, isSQLite, chunk, plan); err != nil {
					return err
				}
			}
			deletes += len(ordered)
		}
		if _, err := s.bumpKindSyncStateTx(ctx, tx, rec.PluginID, rec.KindKey, kind.LibraryID, now, false); err != nil {
			return err
		}
		if res.NextCursor != "" {
			_, err := tx.ExecContext(ctx, "UPDATE plugin_sync_state SET cursor=? WHERE plugin_id=? AND kind_key=?", res.NextCursor, rec.PluginID, rec.KindKey)
			return err
		}
		return nil
	}()
	if err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	refs := make([]core.ItemRef, 0, len(deleted))
	for ref := range deleted {
		refs = append(refs, ref)
	}
	s.forgetPinnedRefs(refs)
	s.noteWrite()
	if droppedFields > 0 {
		s.noteAttention(ctx, rec.PluginID, fmt.Sprintf("dropped %d undeclared field(s) on kind %s", droppedFields, rec.KindKey))
	}
	res.Upserted += upserts
	res.Deleted += deletes
	return nil
}
