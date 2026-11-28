package app

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strconv"

	"github.com/braedonsaunders/ether/internal/catalog"
	"github.com/braedonsaunders/ether/internal/collections"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend"
)

func (a *App) CreateManualTitle(ctx context.Context, input catalog.ManualTitleInput, source *core.ManualTitleSource) (*core.Title, error) {
	if len(input.Collections) > 16 {
		return nil, core.ErrUnsupported
	}
	if input.LibraryID != 0 {
		lib, err := a.libraries.Get(ctx, input.LibraryID)
		if err != nil {
			return nil, err
		}
		if lib.MediaType != core.TypeMovie || (lib.Source != core.LibraryBuiltin && lib.Source != core.LibraryCatalog && lib.Source != core.LibraryCollection) {
			return nil, core.ErrUnsupported
		}
		if lib.Source == core.LibraryCollection {
			id := strconv.FormatInt(lib.CollectionID, 10)
			if !slices.Contains(input.Collections, id) {
				input.Collections = append(input.Collections, id)
			}
		}
	}
	var attached core.ManualTitleSource
	if source != nil {
		ss := a.streamSources()
		if ss == nil {
			return nil, core.ErrUnsupported
		}
		var err error
		attached, err = ss.NormalizeManualSource(ctx, *source)
		if err != nil {
			return nil, err
		}
	}
	var changed []int64
	sortIDs := slices.Clone(input.Collections)
	slices.Sort(sortIDs)
	title, err := a.catalog.CreateManualTitle(ctx, input, func(tx *sql.Tx, key core.RatingKey) error {
		for _, id := range slices.Compact(sortIDs) {
			changedID, err := collections.AddExplicitTitle(ctx, tx, id, key)
			if err != nil {
				return err
			}
			changed = append(changed, changedID)
		}
		if source == nil {
			return nil
		}
		return attachTitleSource(ctx, tx, key, attached)
	})
	if err == nil && len(changed) != 0 && a.collections != nil {
		a.collections.TitleMatchesChanged(changed)
	}
	return title, err
}

func (a *App) manualSource(ctx context.Context, key core.RatingKey) (core.ManualTitleSource, error) {
	var src core.ManualTitleSource
	err := a.db.QueryRowContext(ctx, `SELECT plugin,kind,ref FROM catalog_manual_sources WHERE key=?`, key).Scan(&src.Plugin, &src.Kind, &src.Ref)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return src, err
}

func (a *App) EditTitle(ctx context.Context, key core.RatingKey, edit catalog.TitleEdit) error {
	if err := a.catalog.EditTitle(ctx, key, edit); err != nil {
		return err
	}
	if a.resolver != nil {
		a.resolver.InvalidateDetailVariants()
	}
	return nil
}

func (a *App) TitleLocks(ctx context.Context, key core.RatingKey) ([]string, error) {
	return a.catalog.TitleLocks(ctx, key)
}

func (a *App) EditableTitle(ctx context.Context, key core.RatingKey) (*core.Title, error) {
	return a.catalog.StoredTitle(ctx, key)
}

func (a *App) OwnerTitlePage(ctx context.Context, edited bool, after core.RatingKey, limit int) ([]core.Title, error) {
	return a.catalog.OwnerTitlePage(ctx, edited, after, limit)
}

func (a *App) ManualTitleSuggestions(ctx context.Context, t core.Title) ([]frontend.TitleMatchCandidate, error) {
	refs := []core.ProviderRef{}
	if t.IDs.TMDB != 0 {
		refs = append(refs, core.ProviderRef{Source: core.MetadataTMDB, ID: strconv.FormatInt(t.IDs.TMDB, 10), Type: t.Type})
	} else if t.IDs.IMDB != "" {
		refs = append(refs, core.ProviderRef{Source: "imdb", ID: t.IDs.IMDB, Type: t.Type})
	}
	if len(refs) > 0 {
		source, err := a.matchSource(core.MetadataTMDB, t.Type)
		if err != nil {
			return nil, err
		}
		return a.lookupMetadataMatches(ctx, source, t.Type, refs)
	}
	hits, err := a.SearchMetadataMatches(ctx, core.MetadataTMDB, core.MetadataSearch{Title: t.Title, Year: t.Year, Type: t.Type})
	if err != nil {
		return nil, err
	}
	exact := hits[:0]
	for _, hit := range hits {
		if core.EffectiveSortTitle(hit.Title.Title, "") == core.EffectiveSortTitle(t.Title, "") &&
			(t.Year == 0 || t.Year == hit.Title.Year) {
			exact = append(exact, hit)
		}
	}
	return exact, nil
}

// AttachFileMatch materializes the selected provider record and binds the file
// using the same grant checks as the Create title drawer.
func (a *App) AttachFileMatch(ctx context.Context, ref core.ProviderRef, source core.ManualTitleSource) (core.RatingKey, error) {
	if source.Kind != "file" || a.streamSources() == nil {
		return 0, core.ErrUnsupported
	}
	attached, err := a.streamSources().NormalizeManualSource(ctx, source)
	if err != nil {
		return 0, err
	}
	if _, err := a.matchSource(ref.Source, ref.Type); err != nil {
		return 0, err
	}
	title, err := a.catalog.MaterializeSourceTitle(ctx, ref)
	if err != nil {
		return 0, err
	}
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if err := attachTitleSource(ctx, tx, title.Key, attached); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	a.catalog.CatalogueSourcesChanged()
	return title.Key, nil
}

func attachTitleSource(ctx context.Context, tx *sql.Tx, key core.RatingKey, source core.ManualTitleSource) error {
	res, err := tx.ExecContext(ctx, `INSERT INTO catalog_manual_sources(key,plugin,kind,ref) VALUES(?,?,?,?) ON CONFLICT DO NOTHING`, key, source.Plugin, source.Kind, source.Ref)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return core.ErrUnsupported
	}
	_, err = tx.ExecContext(ctx, `UPDATE catalog_titles SET attached_source=1 WHERE key=?`, key)
	return err
}
