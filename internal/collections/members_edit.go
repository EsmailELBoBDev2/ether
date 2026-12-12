package collections

import (
	"context"
	"slices"

	"github.com/braedonsaunders/ether/internal/core"
)

// maxExcludedKeys bounds a collection's hand-removed titles.
const maxExcludedKeys = 5000

// maxMemberEdit bounds one membership edit.
const maxMemberEdit = 2000

func excludedKeySet(keys []string) map[core.RatingKey]bool {
	if len(keys) == 0 {
		return nil
	}
	out := make(map[core.RatingKey]bool, len(keys))
	for _, raw := range keys {
		if key, err := core.ParseRatingKey(raw); err == nil {
			out[key] = true
		}
	}
	return out
}

// EditMembers adds titles to a collection and removes titles from it by
// hand. Removals take effect in the stored membership immediately, and
// the next queued build evaluates the updated collection.
//
// An added title joins the collection's hand-picked titles source and
// leaves its removed list. A removed title is taken out of the hand-picked
// titles when those are the collection's only source; otherwise (a rule or
// catalogue source could still match it) it is listed in ExcludeKeys, which
// every rebuild applies after the sources and rules until the owner
// restores it with another add.
func (s *Service) EditMembers(ctx context.Context, id string, add, remove, restore []core.RatingKey) (*MemberEdit, error) {
	if len(add)+len(remove)+len(restore) > maxMemberEdit {
		return nil, &ValidationError{Fields: map[string]string{"keys": "Change at most 2000 titles at once"}}
	}
	row, err := s.rowByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if _, dynamic := etherSource(row.spec); dynamic || row.owner != 0 {
		return nil, &ValidationError{Fields: map[string]string{"id": "Choose an editable collection"}}
	}
	sp := cloneSpec(row.spec)
	out := &MemberEdit{}
	changed := applyMemberEdit(&sp, add, remove, out)
	restored := make(map[core.RatingKey]bool, len(restore))
	for _, key := range restore {
		restored[key] = true
	}
	sp.ExcludeKeys = slices.DeleteFunc(sp.ExcludeKeys, func(raw string) bool {
		key, _ := core.ParseRatingKey(raw)
		if !restored[key] {
			return false
		}
		out.Restored++
		changed = true
		return true
	})
	if !changed {
		v := row.view()
		out.Collection = &v
		return out, nil
	}
	if err := s.prepareUpdate(ctx, row, &sp); err != nil {
		return nil, err
	}
	if err := s.saveMemberEdit(ctx, row, sp, add, remove, restore); err != nil {
		return nil, err
	}
	s.forgetRowMemo(ctx)
	s.changed(row.id)
	out.Collection, err = s.GetSpec(ctx, row.publicID())
	if err != nil {
		return nil, err
	}
	return out, nil
}

// saveMemberEdit persists manual exclusions and removes the affected
// stored members together. The expected spec also fences an old rebuild.
func (s *Service) saveMemberEdit(ctx context.Context, row *specRow, sp core.CollectionSpec, add, remove, restore []core.RatingKey) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := s.writeSpecUpdateOn(ctx, tx, row.id, sp, false, nil, false, row); err != nil {
		return err
	}
	retained := make(map[core.RatingKey]bool, len(add)+len(restore))
	for _, keys := range [][]core.RatingKey{add, restore} {
		for _, key := range keys {
			retained[key] = true
		}
	}
	var removedCount int64
	for _, key := range remove {
		if !key.IsTitleKey() || retained[key] {
			continue
		}
		result, err := tx.ExecContext(ctx, `DELETE FROM collections_members WHERE spec_id=? AND key=?`, row.id, int64(key))
		if err != nil {
			return err
		}
		count, err := result.RowsAffected()
		if err != nil {
			return err
		}
		removedCount += count
	}
	if removedCount > 0 {
		if _, err := tx.ExecContext(ctx, `UPDATE collections_specs SET item_count=CASE WHEN item_count>=? THEN item_count-? ELSE 0 END,changed_at=?
			WHERE id=?`, removedCount, removedCount, s.now().Unix(), row.id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// MemberEdit reports a membership edit: the saved collection, how many
// titles were added and removed, and how many did not fit its media type.
type MemberEdit struct {
	Collection *core.CollectionSpec `json:"collection"`
	Added      int                  `json:"added"`
	Removed    int                  `json:"removed"`
	Restored   int                  `json:"restored"`
	Skipped    int                  `json:"skipped"`
}

// applyMemberEdit changes sp in place, counts into out, and reports whether
// sp changed. A title of the wrong type for the collection is skipped.
func applyMemberEdit(sp *core.CollectionSpec, add, remove []core.RatingKey, out *MemberEdit) bool {
	fits := func(key core.RatingKey) bool {
		// Hand-picked titles are movies and shows (titlesKind.Validate).
		switch key.Kind() {
		case core.KindMovie:
			return sp.MediaType != MediaShow
		case core.KindShow:
			return sp.MediaType != MediaMovie
		}
		return false
	}
	pickedCount := func() int {
		n := 0
		for _, src := range sp.Sources {
			if src.Kind == "titles" {
				n += len(src.Keys)
			}
		}
		return n
	}
	onlyPicked := len(sp.Sources) > 0 && !slices.ContainsFunc(sp.Sources, func(src core.CollectionSource) bool { return src.Kind != "titles" })
	changed := false
	for _, key := range remove {
		if !key.IsTitleKey() {
			out.Skipped++
			continue
		}
		out.Removed++
		raw := key.String()
		picked := false
		// The last hand-picked title stays listed (a titles source needs
		// one) and is removed through ExcludeKeys instead.
		if onlyPicked && pickedCount() > 1 {
			for i := range sp.Sources {
				src := &sp.Sources[i]
				if slices.Contains(src.Keys, raw) {
					src.Keys = slices.DeleteFunc(src.Keys, func(k string) bool { return k == raw })
					picked, changed = true, true
				}
			}
			if picked && pickedCount() == 0 {
				// Every listed copy was this title: keep one listed and
				// exclude it instead.
				sp.Sources[0].Keys = []string{raw}
				picked = false
			}
			sp.Sources = slices.DeleteFunc(sp.Sources, func(src core.CollectionSource) bool {
				return src.Kind == "titles" && len(src.Keys) == 0
			})
		}
		if !picked && !slices.Contains(sp.ExcludeKeys, raw) {
			sp.ExcludeKeys = append(sp.ExcludeKeys, raw)
			changed = true
		}
	}
	for _, key := range add {
		if !fits(key) {
			out.Skipped++
			continue
		}
		out.Added++
		raw := key.String()
		if slices.Contains(sp.ExcludeKeys, raw) {
			sp.ExcludeKeys = slices.DeleteFunc(sp.ExcludeKeys, func(k string) bool { return k == raw })
			changed = true
		}
		listed := false
		first := -1
		for i := range sp.Sources {
			if sp.Sources[i].Kind != "titles" {
				continue
			}
			if first < 0 {
				first = i
			}
			if slices.Contains(sp.Sources[i].Keys, raw) {
				listed = true
			}
		}
		if listed {
			continue
		}
		if first < 0 {
			sp.Sources = append(sp.Sources, core.CollectionSource{Kind: "titles", Keys: []string{raw}})
		} else {
			sp.Sources[first].Keys = append(sp.Sources[first].Keys, raw)
		}
		changed = true
	}
	if len(sp.ExcludeKeys) == 0 {
		sp.ExcludeKeys = nil
	}
	return changed
}
