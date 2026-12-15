package catalog

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/reqmemo"
	"github.com/braedonsaunders/ether/internal/store"
	"github.com/braedonsaunders/ether/internal/viewerpolicy"
)

func init() {
	store.Register("catalog", 67, `
		CREATE INDEX catalog_genres_folded_key ON catalog_genres(LOWER(genre), key);
		CREATE INDEX catalog_studios_folded_key ON catalog_studios(LOWER(studio), key);`)
}

func (c *Catalog) collectionCardQuery(ctx context.Context, f core.Filter, id int64, facet, value string, anyPersonal *core.FilterGroup, releaseMode string, lookahead, facetLimit int) (from, where, position string, args []any, err error) {
	f = c.viewerPaging(ctx, normalizeConsoleFilter(f))
	f.CatalogCandidates = false
	upcoming := releaseMode == "mixed" || releaseMode == "upcoming"
	where, args, err = c.browseWhereMode(f, upcoming)
	if err != nil {
		return "", "", "", nil, err
	}
	if upcoming {
		rules, ruleArgs := c.browseViewerRules(f)
		if len(rules) > 0 {
			where += " AND " + strings.Join(rules, " AND ")
			args = append(args, ruleArgs...)
		}
		now := c.now()
		where += " AND t.adult=0 AND t.release_known=1 AND t.released_ts<=?"
		args = append(args, now.AddDate(0, 0, lookahead).Unix())
		if releaseMode == "upcoming" {
			where += " AND t.released_ts>?"
			args = append(args, now.Unix())
		}
	}
	from, position = "collections_members m", "m.pos"
	seek, bind := "m.spec_id=? AND m.shared=1", []any{id}
	d := store.DialectOf(c.db)
	switch facet {
	case "genre":
		from, position = "catalog_genres m", "m.key"
		seek, bind = store.FoldShadowEqSQL(d, "m.genre", "m.genre_fold", value)
	case "studio":
		from, position = "catalog_studios m", "m.key"
		seek, bind = store.FoldShadowEqSQL(d, "m.studio", "m.studio_fold", value)
	case "":
		if anyPersonal != nil {
			expr, values, err := c.compileBrowseGroup(anyPersonal, "t", 0, f.Type)
			if err != nil {
				return "", "", "", nil, err
			}
			seek = "m.spec_id=? AND (m.shared=1 OR (" + expr + "))"
			bind = append(bind, values...)
		}
	}
	if facet != "" && facetLimit > 0 {
		// Bound a dynamic facet before joining against the catalogue or
		// applying viewer predicates. Persisted collections already have a cap.
		from = "(SELECT key FROM " + from + " WHERE " + seek + " ORDER BY key LIMIT ?) m"
		seek = "1=1"
		bind = append(bind, facetLimit)
	}
	// Keep SQLite on the narrow member/facet index instead of a catalogue-wide index.
	return from + " CROSS JOIN catalog_titles t", "t.key=m.key AND (" + seek + ") AND " + where, position, append(bind, args...), nil
}

// CollectionCardSample reads one authorized artwork record without loading members.
func (c *Catalog) CollectionCardSample(ctx context.Context, f core.Filter, id int64, facet, value string, anyPersonal *core.FilterGroup, releaseMode string, lookahead int) (core.Title, error) {
	from, where, _, args, err := c.collectionCardQuery(ctx, f, id, facet, value, anyPersonal, releaseMode, lookahead, 0)
	if err != nil {
		return core.Title{}, err
	}
	query := "SELECT t.key,t.type,t.poster,t.backdrop FROM " + from + " WHERE " + where + " LIMIT 1"
	var sample core.Title
	err = c.db.QueryRowContext(ctx, query, args...).Scan(&sample.Key, &sample.Type, &sample.PosterPath, &sample.BackdropPath)
	if errors.Is(err, sql.ErrNoRows) {
		return core.Title{}, nil
	}
	return sample, err
}

// CollectionCardMembers seeks one page in persisted member order (facet key
// order for local facet collections). Only the selected page is hydrated.
func (c *Catalog) CollectionCardMembers(ctx context.Context, f core.Filter, id int64, facet, value string, anyPersonal *core.FilterGroup, releaseMode string, lookahead int, after int64, limit int) ([]core.CollectionCardMember, error) {
	return c.collectionCardMembers(ctx, f, id, facet, value, anyPersonal, releaseMode, lookahead, after, limit, 0)
}

// CollectionLayoutMembers reads the bounded candidate window used by collection page rows.
func (c *Catalog) CollectionLayoutMembers(ctx context.Context, f core.Filter, id int64, facet, value string, anyPersonal *core.FilterGroup, releaseMode string, lookahead, limit, candidateLimit int) ([]core.CollectionCardMember, error) {
	return c.collectionCardMembers(ctx, f, id, facet, value, anyPersonal, releaseMode, lookahead, -1, limit, candidateLimit)
}

func (c *Catalog) collectionCardMembers(ctx context.Context, f core.Filter, id int64, facet, value string, anyPersonal *core.FilterGroup, releaseMode string, lookahead int, after int64, limit, facetLimit int) ([]core.CollectionCardMember, error) {
	from, where, position, args, err := c.collectionCardQuery(ctx, f, id, facet, value, anyPersonal, releaseMode, lookahead, facetLimit)
	if err != nil {
		return nil, err
	}
	selectClause := "SELECT "
	if facet != "" {
		// Facet rows can contain multiple spellings of the same value.
		selectClause = "SELECT DISTINCT "
	}
	query := selectClause + position + ",t.key,t.added_at FROM " + from + " WHERE " + where +
		" AND " + position + ">? ORDER BY " + position + " LIMIT ?"
	rows, err := c.db.QueryContext(ctx, query, append(args, after, limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var members []core.CollectionCardMember
	for rows.Next() {
		var member core.CollectionCardMember
		var added int64
		if err := rows.Scan(&member.Position, &member.Key, &added); err != nil {
			return nil, err
		}
		if added != 0 {
			member.CatalogAddedAt = time.Unix(added, 0)
		}
		members = append(members, member)
	}
	return members, rows.Err()
}

// CollectionCardCount counts indexed members under the same predicates as
// the read page. The collection's configured limit is applied before counting.
func (c *Catalog) CollectionCardCount(ctx context.Context, f core.Filter, id int64, facet, value string, anyPersonal *core.FilterGroup, releaseMode string, lookahead, limit int) (int, error) {
	from, where, _, args, err := c.collectionCardQuery(ctx, f, id, facet, value, anyPersonal, releaseMode, lookahead, 0)
	if err != nil {
		return 0, err
	}
	query := "SELECT COUNT(*) FROM (SELECT DISTINCT t.key FROM " + from + " WHERE " + where
	if limit > 0 {
		query += " LIMIT ?"
		args = append(args, limit)
	}
	var count int
	err = c.db.QueryRowContext(ctx, query+") visible_members", args...).Scan(&count)
	return count, err
}

// HomeNetworkPresent seeks the studio facet and stops at the first visible
// title. Unlike the ranked window, presence must also work for a viewer who
// only has an obscure title from a large network in a shared library.
func (c *Catalog) HomeNetworkPresent(ctx context.Context, filter core.Filter, name string, memo func(string, func() (core.Title, error)) (core.Title, error)) (core.Title, error) {
	from, where, _, args, err := c.collectionCardQuery(ctx, filter, 0, "studio", strings.ToLower(name), nil, "", 0, 0)
	if err != nil {
		return core.Title{}, err
	}
	query := "SELECT t.key,t.popularity,t.released_ts FROM " + from + " WHERE " + where + " LIMIT 1"
	read := func() (core.Title, error) {
		var title core.Title
		var stamp int64
		err := c.db.QueryRowContext(ctx, query, args...).Scan(&title.Key, &title.Popularity, &stamp)
		if errors.Is(err, sql.ErrNoRows) {
			return core.Title{}, nil
		}
		if stamp != 0 {
			title.Released = time.Unix(stamp, 0)
		}
		return title, err
	}
	if memo == nil {
		return read()
	}
	epoch, err := reqmemo.Do(ctx, "home-network-policy-epoch", func() (int64, error) {
		return viewerpolicy.Read(ctx, c.db)
	})
	if err != nil {
		return read()
	}
	// Include the compiled viewer predicates, policy revisions and every bound
	// value. A changed share, gate or library immediately uses a different key.
	key := sha256.Sum256(fmt.Appendf(nil, "%d:%d:%d:%q:%#v", c.WriteGeneration(), epoch, filter.GateRev, query, args))
	return memo(string(key[:]), read)
}

// HomeNetworkFacet ranks a bounded cohort from the studio index and the
// existing popularity snapshot. The studio cohort supplies results for
// smaller networks that never reach the leading popularity window.
func (c *Catalog) HomeNetworkFacet(ctx context.Context, filter core.Filter, name string, limit int) ([]core.Title, error) {
	const candidates = 2048
	name = strings.ToLower(name)
	from, where, _, args, err := c.collectionCardQuery(ctx, filter, 0, "studio", name, nil, "", 0, candidates)
	if err != nil {
		return nil, err
	}
	const project = "SELECT t.key,t.popularity,t.released_ts FROM "
	query := project + from + " WHERE " + where
	if c.rankReady.Load() {
		f := c.viewerPaging(ctx, normalizeConsoleFilter(filter))
		f.CatalogCandidates = false
		policy, params, err := c.browseWhereMode(f, false)
		if err != nil {
			return nil, err
		}
		facet, facetArgs := store.FoldShadowEqSQL(store.DialectOf(c.db), "s.studio", "s.studio_fold", name)
		query += " UNION " + project + "(SELECT key FROM catalog_rank WHERE type='show' AND browsable=1 AND adult=0 ORDER BY rk,key LIMIT ?) r" +
			" CROSS JOIN catalog_titles t WHERE t.key=r.key AND (" + policy + ") AND EXISTS (SELECT 1 FROM catalog_studios s WHERE s.key=t.key AND " + facet + ")"
		args = append(args, candidates)
		args = append(args, params...)
		args = append(args, facetArgs...)
	}
	query = "SELECT DISTINCT key,popularity,released_ts FROM (" + query + ") network_titles ORDER BY popularity DESC,released_ts DESC,key LIMIT ?"
	rows, err := c.db.QueryContext(ctx, query, append(args, limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []core.Title
	for rows.Next() {
		var title core.Title
		var released int64
		if err := rows.Scan(&title.Key, &title.Popularity, &released); err != nil {
			return nil, err
		}
		if released != 0 {
			title.Released = time.Unix(released, 0)
		}
		out = append(out, title)
	}
	return out, rows.Err()
}
