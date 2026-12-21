package pluginitems

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"slices"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/lru"
	"github.com/braedonsaunders/ether/internal/store"
	"github.com/braedonsaunders/ether/internal/viewerpolicy"
)

const (
	shelfPublicationLifetime = 7 * 24 * time.Hour
	shelfPublicationMaxBytes = 128 << 10
	shelfPublicationMaxRows  = 64
	shelfPublicationMaxItems = 20
)

func init() {
	store.RegisterAfterVersion("plugin_shelf_publications", 1, "pluginitems", 1)
	store.RegisterAfterVersion("plugin_shelf_publications", 1, "viewer_policy", 14)
	store.Register("plugin_shelf_publications", 1, `CREATE TABLE plugin_shelf_publications (
		scope TEXT PRIMARY KEY, viewer_id BIGINT NOT NULL, policy BIGINT NOT NULL, revision BIGINT NOT NULL,
		observed BIGINT NOT NULL, expires BIGINT NOT NULL, refs TEXT NOT NULL
	);`)
	store.RegisterLocalTable("plugin_shelf_publications")
	store.RegisterViewerTable("plugin_shelf_publications", "plugin_shelf_publications", "viewer_id", store.ViewerMergeDrop)
}

type shelfPublishedItem struct {
	Ref core.ItemRef
	Key core.RatingKey
}

type shelfPublicationReceipt struct {
	policy, observed int64
	revision         uint64
	refs             [32]byte
}

// BrowseShelfPages keeps only catalogue candidate identities. A recovering
// page still runs every current query predicate over those candidates.
func (s *Service) BrowseShelfPages(ctx context.Context, scope string, publish bool, queries []BrowseQuery) ([]BrowsePage, error) {
	if scope == "" || len(queries) == 0 || len(queries) > shelfPublicationMaxRows {
		return s.BrowseBatch(ctx, queries)
	}
	viewer := queries[0].ViewerID
	for _, q := range queries {
		if q.ShelfPolicy == nil || viewer <= 0 || q.ViewerID != viewer || q.Limit <= 0 || q.Limit > shelfPublicationMaxItems || !q.NoTotal ||
			q.Cursor != "" || q.Offset != 0 || q.ParentRef != "" || q.MemberRefs != nil || q.Hidden {
			return s.BrowseBatch(ctx, queries)
		}
	}
	readCtx, done, err := s.beginCatalogueReadWithGenreReceipt(ctx, true)
	if err != nil {
		return nil, err
	}
	defer done()
	observed := time.Now().UnixMilli()
	pending := false
	readCtx = core.WithHomeWorkPending(readCtx, func() { pending = true })
	pages, err := s.BrowseBatch(readCtx, queries)
	if err != nil {
		return nil, err
	}
	if pending {
		core.ReportHomeWorkPending(ctx)
	}
	if !pending && !publish {
		return pages, nil
	}
	var policy int64
	if err := s.catalogueReader(readCtx).QueryRowContext(readCtx, `SELECT generation FROM viewer_policy_generation WHERE id=1`).Scan(&policy); err != nil {
		return pages, nil
	}
	// The current compiled policy also fences local configuration, including
	// install-specific rating treatment, independently of the durable epoch.
	q := queries[0]
	rank := *q.ShelfPolicy
	rank.LibraryPolicy, rank.ScopePolicy, rank.CollectionID = q.Policy, q.ScopePolicy, q.CollectionID
	rank.TitleGenresIndexed = s.titleGenresIndexed(readCtx)
	program := shelfStaticProgram(store.DialectOf(s.db), rank)
	scopeHash, _ := json.Marshal([]any{scope, program.hash, rank.Viewer.DigitalOnly, rank.Viewer.AllowUpcoming})
	sum := sha256.Sum256(scopeHash)
	scope = hex.EncodeToString(sum[:])
	if !pending {
		s.queueShelfPublication(scope, viewer, policy, s.snapshot(readCtx).revision.data, observed, pages)
		return pages, nil
	}

	var raw string
	err = s.catalogueReader(readCtx).QueryRowContext(readCtx, `SELECT refs FROM plugin_shelf_publications
		WHERE scope=? AND viewer_id=? AND policy=? AND expires>?`, scope, viewer, policy, observed).Scan(&raw)
	if err != nil || len(raw) > shelfPublicationMaxBytes {
		return pages, nil
	}
	var refs [][]shelfPublishedItem
	if json.Unmarshal([]byte(raw), &refs) != nil || len(refs) != len(queries) {
		return pages, nil
	}
	bounded := make([]BrowseQuery, len(queries))
	copy(bounded, queries)
	for i, q := range bounded {
		if len(refs[i]) > q.Limit {
			return pages, nil
		}
		bounded[i].shelfRefs = make([]core.ItemRef, 0, len(refs[i]))
		col, _, _, _ := parseBrowseSort(q)
		if !slices.Contains(shelfRatingSorts, col) || len(pages[i].Items) != 0 {
			continue
		}
		for _, item := range refs[i] {
			ref := item.Ref
			if q.CollectionID > 0 && item.Key.IsPluginPartKey() {
				ref = core.ItemRef(item.Key.String())
			}
			bounded[i].shelfRefs = append(bounded[i].shelfRefs, ref)
		}
	}
	fallback, err := s.BrowseBatch(readCtx, bounded)
	if err != nil {
		return nil, err
	}
	done()
	if current, err := viewerpolicy.Read(ctx, s.db); err != nil || current != policy {
		return pages, nil
	}
	for i, page := range fallback {
		byKey := make(map[core.RatingKey]core.KindItem, len(page.Items))
		for _, item := range page.Items {
			byKey[item.Key] = item
		}
		for _, saved := range refs[i] {
			if item, ok := byKey[saved.Key]; ok && item.Ref == saved.Ref {
				pages[i].Items = append(pages[i].Items, item)
			}
		}
	}
	return pages, nil
}

func (s *Service) queueShelfPublication(scope string, viewer, policy int64, revision uint64, observed int64, pages []BrowsePage) {
	refs := make([][]shelfPublishedItem, len(pages))
	for i, page := range pages {
		for _, item := range page.Items {
			refs[i] = append(refs[i], shelfPublishedItem{Ref: item.Ref, Key: item.Key})
		}
	}
	raw, err := json.Marshal(refs)
	if err != nil || len(raw) > shelfPublicationMaxBytes {
		return
	}
	receipt := shelfPublicationReceipt{policy: policy, observed: observed, revision: revision, refs: sha256.Sum256(raw)}
	s.shelfPublicationMu.Lock()
	defer s.shelfPublicationMu.Unlock()
	if s.shelfPublicationReceipts == nil {
		s.shelfPublicationReceipts = lru.New(lru.Options[string, shelfPublicationReceipt]{MaxEntries: 512})
	}
	prior, known := s.shelfPublicationReceipts.Get(scope)
	if known {
		if prior.policy > policy || prior.policy == policy && (prior.revision > revision || prior.revision == revision && prior.observed > observed) {
			return
		}
		if prior.policy == policy && prior.refs == receipt.refs && observed-prior.observed < (shelfPublicationLifetime/2).Milliseconds() {
			return
		}
	}
	store.SubmitOnlineWork(s.db, "plugin-shelf-publication:"+scope, func(ctx context.Context, tx *sql.Tx) (bool, error) {
		_, err := tx.ExecContext(ctx, `INSERT INTO plugin_shelf_publications(scope,viewer_id,policy,revision,observed,expires,refs)
			SELECT ?,?,generation,?,?,?,? FROM viewer_policy_generation WHERE id=1 AND generation=?
			ON CONFLICT(scope) DO UPDATE SET policy=excluded.policy,revision=excluded.revision,
			observed=excluded.observed,expires=excluded.expires,refs=excluded.refs
			WHERE excluded.policy>plugin_shelf_publications.policy OR (excluded.policy=plugin_shelf_publications.policy AND
			(excluded.revision>plugin_shelf_publications.revision OR
			(excluded.revision=plugin_shelf_publications.revision AND excluded.observed>=plugin_shelf_publications.observed)))`,
			scope, viewer, revision, observed, observed+shelfPublicationLifetime.Milliseconds(), string(raw), policy)
		return err == nil, err
	})
	s.shelfPublicationReceipts.Add(scope, receipt)
}

func (s *Service) PruneShelfPublications(ctx context.Context) (int64, error) {
	now := time.Now().UnixMilli()
	return store.PruneBatchedIfAny(ctx, store.BackgroundDB(s.db), `SELECT 1 FROM plugin_shelf_publications WHERE expires<=?`, []any{now},
		`DELETE FROM plugin_shelf_publications WHERE scope IN (SELECT scope FROM plugin_shelf_publications WHERE expires<=? LIMIT ?)`, now)
}
