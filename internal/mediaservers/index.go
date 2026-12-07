package mediaservers

import (
	"context"
	"maps"
	"strings"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

// IndexRevision keys cached SQL counts by the last completed index write.
func (s *Service) IndexRevision() uint64 {
	if s == nil {
		return 0
	}
	return s.indexRevision.Load()
}

// RunIndex keeps a SQL lookup table for paginated libraries. Readers can probe
// one candidate at a time without binding or building a library-sized list.
func (s *Service) RunIndex(ctx context.Context) {
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	var last map[core.Protocol]map[core.RatingKey]struct{}
	var lastHeld *map[core.Protocol]core.StepAsideHeld
	var lastCatalog uint64
	var lastWindow int64
	var lastBuild time.Time
	for {
		held, gen, window := s.held.Load(), s.cat.WriteGeneration(), time.Now().Unix()/600
		if last == nil || held != lastHeld || (held != nil && (window != lastWindow || (gen != lastCatalog && time.Since(lastBuild) >= time.Minute))) {
			next, err := s.indexKeys(ctx, held)
			if err == nil && !sameIndex(last, next) {
				err = s.updateIndex(ctx, last, next)
			}
			if err == nil {
				last, lastHeld, lastCatalog, lastWindow = next, held, gen, window
				lastBuild = time.Now()
			} else if ctx.Err() == nil {
				s.log.Warn("update media server index", "error", err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func sameIndex(a, b map[core.Protocol]map[core.RatingKey]struct{}) bool {
	if a == nil || len(a) != len(b) {
		return false
	}
	for protocol, keys := range a {
		if !maps.Equal(keys, b[protocol]) {
			return false
		}
	}
	return true
}

func (s *Service) indexKeys(ctx context.Context, held *map[core.Protocol]core.StepAsideHeld) (map[core.Protocol]map[core.RatingKey]struct{}, error) {
	out := make(map[core.Protocol]map[core.RatingKey]struct{})
	if held == nil {
		return out, nil
	}
	for protocol, h := range *held {
		aired, err := s.cat.AiredShowEpisodes(ctx, h.Shows)
		if err != nil {
			return nil, err
		}
		shows, seasons := core.StepAsideCompleteness(h.Episodes, aired, true)
		keys := make(map[core.RatingKey]struct{}, len(shows)+len(seasons)+len(h.Movies)+len(h.Episodes))
		for _, group := range []map[core.RatingKey]struct{}{shows, seasons, h.Movies, h.Episodes} {
			maps.Copy(keys, group)
		}
		out[protocol] = keys
	}
	return out, nil
}

func (s *Service) updateIndex(ctx context.Context, previous, next map[core.Protocol]map[core.RatingKey]struct{}) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if previous == nil {
		// Leadership can move between nodes. Start by reconciling the
		// persisted state with the new leader's compiled snapshot.
		if _, err := tx.ExecContext(ctx, "DELETE FROM media_server_hidden"); err != nil {
			return err
		}
	}
	for protocol, keys := range previous {
		removed := indexDifference(keys, next[protocol])
		for chunk := range store.Chunks(removed, 200) {
			args := make([]any, 1, len(chunk)+1)
			args[0] = protocol
			for _, key := range chunk {
				args = append(args, key)
			}
			bindings := strings.TrimSuffix(strings.Repeat("?,", len(chunk)), ",")
			if _, err := tx.ExecContext(ctx, "DELETE FROM media_server_hidden WHERE protocol=? AND key IN ("+bindings+")", args...); err != nil {
				return err
			}
		}
	}
	for protocol, keys := range next {
		added := indexDifference(keys, previous[protocol])
		for chunk := range store.Chunks(added, 200) {
			args := make([]any, 0, 2*len(chunk))
			for _, key := range chunk {
				args = append(args, protocol, key)
			}
			values := strings.TrimSuffix(strings.Repeat("(?,?),", len(chunk)), ",")
			if _, err := tx.ExecContext(ctx, "INSERT INTO media_server_hidden(protocol,key) VALUES "+values, args...); err != nil {
				return err
			}
		}
	}
	var revision uint64
	if err := tx.QueryRowContext(ctx, "UPDATE media_server_index SET revision=revision+1 WHERE id=1 RETURNING revision").Scan(&revision); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.mu.Lock()
	s.indexRevision.Store(revision)
	s.mu.Unlock()
	return nil
}

func indexDifference(a, b map[core.RatingKey]struct{}) []core.RatingKey {
	var keys []core.RatingKey
	for key := range a {
		if _, ok := b[key]; !ok {
			keys = append(keys, key)
		}
	}
	return keys
}
