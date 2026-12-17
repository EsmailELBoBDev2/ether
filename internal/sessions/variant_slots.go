package sessions

import (
	"context"
	"database/sql"
	"slices"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

func fixedSlotOrdinal(selector string) int64 {
	slot, ok := core.ParseVersionSlotSelector(selector)
	if !ok {
		return 0
	}
	n := int64(0)
	switch slot.Kind {
	case "alternative":
		if slot.Ordinal >= 0 && slot.Ordinal < 5 {
			n = 1 + int64(slot.Ordinal)
		}
	case "distinct":
		if slot.Ordinal >= 0 && slot.Ordinal < 3 {
			n = 6 + int64(slot.Ordinal)
		}
	case "copy":
		n = 9
	case "stream":
		n = 10
	case "resolution":
		switch slot.Height {
		case 480, 720, 1080, 2160:
			n = 16 + int64(slices.Index([]int{480, 720, 1080, 2160}, slot.Height))
		}
	case "tier":
		height := tierHeightOrdinal(slot.Height)
		source := slices.Index([]string{"", "remux", "disc", "web"}, slot.Source)
		if height >= 0 && source >= 0 && slot.Ordinal >= 0 && slot.Ordinal <= 5 && (source == 0 || slot.Ordinal == 0) {
			choice := slot.Ordinal
			if source != 0 {
				choice = 5 + source
			}
			n = 128 + 9*height + int64(choice)
		}
	}
	if n == 0 || fixedSlotSelector(n) != selector {
		return 0
	}
	return n
}

func tierHeightOrdinal(height int) int64 {
	switch height {
	case 720:
		return 480
	case 1080:
		return 481
	case 2160:
		return 482
	default:
		if height >= 1 && height <= 480 {
			return int64(height - 1)
		}
		return -1
	}
}

func fixedSlotSelector(n int64) string {
	var v core.VersionSlotSelector
	switch {
	case n >= 1 && n <= 5:
		v.Kind, v.Ordinal = "alternative", int(n-1)
	case n >= 6 && n <= 8:
		v.Kind, v.Ordinal = "distinct", int(n-6)
	case n == 9:
		v.Kind = "copy"
	case n == 10:
		v.Kind = "stream"
	case n >= 16 && n <= 19:
		v.Kind, v.Height = "resolution", []int{480, 720, 1080, 2160}[n-16]
	case n >= 128:
		height, choice := (n-128)/9, (n-128)%9
		v.Kind = "tier"
		switch height {
		case 480:
			v.Height = 720
		case 481:
			v.Height = 1080
		case 482:
			v.Height = 2160
		default:
			if height >= 480 {
				return ""
			}
			v.Height = int(height + 1)
		}
		if choice <= 5 {
			v.Ordinal = int(choice)
		} else {
			v.Source = []string{"remux", "disc", "web"}[choice-6]
		}
	default:
		return ""
	}
	return v.ID()
}

func configuredPartRef(db *sql.DB, id int64) (VariantRef, bool) {
	selector := fixedSlotSelector(id % core.ConfiguredVersionPartStride)
	if db == nil || !core.IsConfiguredVersionPartID(id) || selector == "" {
		return VariantRef{}, false
	}
	var key core.RatingKey
	err := db.QueryRow(`SELECT rating_key FROM catalog_plex_part_anchors WHERE id=?`, id/core.ConfiguredVersionPartStride).Scan(&key)
	return VariantRef{Key: key, ReleaseID: selector}, err == nil
}

func (r *VariantIDs) configuredParts(ctx context.Context, refs []VariantRef) (map[VariantRef]int64, error) {
	found := make(map[VariantRef]int64)
	byKey := make(map[core.RatingKey][]VariantRef)
	var keys []core.RatingKey
	for _, ref := range refs {
		if fixedSlotOrdinal(ref.ReleaseID) == 0 || (ref.Key.Kind() != core.KindMovie && ref.Key.Kind() != core.KindEpisode) {
			continue
		}
		if _, exists := byKey[ref.Key]; !exists {
			keys = append(keys, ref.Key)
		}
		byKey[ref.Key] = append(byKey[ref.Key], ref)
	}
	for chunk := range store.Chunks(keys, variantTouchChunk) {
		args := make([]any, len(chunk))
		for i, key := range chunk {
			args[i] = key
		}
		rows, err := r.db.QueryContext(ctx, `SELECT rating_key,id FROM catalog_plex_part_anchors WHERE rating_key IN (`+store.Placeholders(len(args))+`)`, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var key core.RatingKey
			var anchor int64
			if err := rows.Scan(&key, &anchor); err != nil {
				rows.Close()
				return nil, err
			}
			if anchor >= core.ConfiguredVersionPartEnd/core.ConfiguredVersionPartStride {
				continue
			}
			for _, ref := range byKey[key] {
				found[ref] = anchor*core.ConfiguredVersionPartStride + fixedSlotOrdinal(ref.ReleaseID)
			}
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
	}
	return found, nil
}
