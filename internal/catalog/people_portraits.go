package catalog

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

func (c *Catalog) hydratePeopleAvailability(ctx context.Context, items []core.Title, facts core.TitleFacts, needsAvailabilityFacts func(core.Title) bool) error {
	if needsAvailabilityFacts == nil || len(items) == 0 {
		return nil
	}
	var availabilityRows []core.Title
	var positions []int
	for n, title := range items {
		if needsAvailabilityFacts(title) {
			availabilityRows = append(availabilityRows, title)
			positions = append(positions, n)
		}
	}
	if err := c.hydrateFacts(ctx, availabilityRows, core.VisibilityFacts&^facts); err != nil {
		return err
	}
	for n, pos := range positions {
		items[pos] = availabilityRows[n]
	}
	return nil
}

// CachedPortraitTitles reads fresh visibility facts and the requested credits,
// never the minute cache. Movie/show portraits need no episode counts, trailers,
// alternate names or other people's credits. Child titles keep the full reader
// because their visibility can inherit parent facts. The caller owns the policy
// lease and must repeat this read and fence changes before publishing results.
func (c *Catalog) CachedPortraitTitles(ctx context.Context, subjects map[core.RatingKey][]int64, cfg config.Catalog, now time.Time, facts core.TitleFacts, needsAvailabilityFacts func(core.Title) bool) (map[core.RatingKey]core.Title, error) {
	return c.cachedPortraitTitles(ctx, subjects, cfg, now, facts, needsAvailabilityFacts, false)
}

// RecheckPortraitTitles repeats current visibility and named-credit membership.
// Only the initial read needs portrait/IMDb metadata; this result never escapes
// the final membership proof.
func (c *Catalog) RecheckPortraitTitles(ctx context.Context, subjects map[core.RatingKey][]int64, cfg config.Catalog, now time.Time, facts core.TitleFacts, needsAvailabilityFacts func(core.Title) bool) (map[core.RatingKey]core.Title, error) {
	return c.cachedPortraitTitles(ctx, subjects, cfg, now, facts, needsAvailabilityFacts, true)
}

func (c *Catalog) cachedPortraitTitles(ctx context.Context, subjects map[core.RatingKey][]int64, cfg config.Catalog, now time.Time, facts core.TitleFacts, needsAvailabilityFacts func(core.Title) bool, membershipOnly bool) (map[core.RatingKey]core.Title, error) {
	filter := c.visibilityFilter()
	facts |= c.policyFacts(filter) | core.FactHomeRelease
	var keys, children []core.RatingKey
	for key := range subjects {
		if key.Kind() == core.KindMovie || key.Kind() == core.KindShow {
			keys = append(keys, key)
		} else {
			children = append(children, key)
		}
	}
	slices.Sort(keys)
	out := make(map[core.RatingKey]core.Title, len(subjects))
	if len(children) > 0 {
		var err error
		out, err = c.CachedCreditTitles(ctx, children, cfg, now)
		if err != nil {
			return nil, err
		}
	}
	for part := range store.Chunks(keys, 100) {
		args := make([]any, len(part))
		for i, k := range part {
			args[i] = int64(k)
		}
		// A viewer's safety policy can need facts even when the catalogue
		// filter is passive.
		items, err := c.readVisibilityRowFacts(ctx, args, facts, facts != 0, false)
		if err != nil {
			return nil, err
		}
		if err := c.hydratePeopleAvailability(ctx, items, facts, needsAvailabilityFacts); err != nil {
			return nil, err
		}
		for _, title := range items {
			upcoming := cfg.ShowUpcomingMovies && title.Type == core.TypeMovie && !title.Released.IsZero() && title.Released.After(now)
			if !c.cachedListVisible(&title) || title.Adult || (!upcoming && !title.IsReleased(now)) || (!c.isTitleOrShowOwnerIncluded(&title) && filter.Hidden(&title)) || (!upcoming && cfg.ReleaseMode == config.ModeDigital && !c.homeVisibleAt(ctx, &title, now, cfg.HomeReleaseOffsetDays)) {
				continue
			}
			out[title.Key] = title
		}
	}
	// Exact pairs keep work independent of unrelated credits on the same title.
	var pairs []personKey
	for _, key := range keys {
		if _, ok := out[key]; !ok {
			continue
		}
		seen := map[int64]bool{}
		for _, id := range subjects[key] {
			if id > 0 && !seen[id] {
				pairs = append(pairs, personKey{id, key})
				seen[id] = true
			}
		}
	}
	if len(pairs) > 0 {
		values := make([][2]int64, len(pairs))
		for i, pair := range pairs {
			values[i] = [2]int64{int64(pair.key), pair.person}
		}
		payload, err := json.Marshal(values)
		if err != nil {
			return nil, err
		}
		wanted := `SELECT json_extract(value,'$[0]'), json_extract(value,'$[1]') FROM json_each(?)`
		if store.DialectOf(c.db) == store.Postgres {
			wanted = `SELECT CAST(value->>0 AS BIGINT), CAST(value->>1 AS BIGINT) FROM json_array_elements(CAST(? AS JSON))`
		}
		query := `SELECT cr.key, cr.person_tmdb, cr.kind, cr.name, cr.role, cr.thumb,
			cr.provider_id, COALESCE(p.imdb,''), cr.ord
			FROM wanted w CROSS JOIN catalog_credits cr LEFT JOIN catalog_people p ON p.person_tmdb=cr.person_tmdb
			WHERE cr.key=w.key AND cr.person_tmdb=w.person ORDER BY cr.key,cr.kind,cr.ord`
		if membershipOnly {
			query = `SELECT cr.key, cr.person_tmdb, 'cast', MAX(cr.name), '', '', '', '', 0
				FROM wanted w CROSS JOIN catalog_credits cr
				WHERE cr.key=w.key AND cr.person_tmdb=w.person AND cr.name<>''
				GROUP BY cr.key,cr.person_tmdb`
		}
		rows, err := c.db.QueryContext(ctx, `WITH wanted(key,person) AS (`+wanted+`) `+query, string(payload))
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var key core.RatingKey
			var person core.Person
			var kind string
			var ord int
			if err := rows.Scan(&key, &person.TMDB, &kind, &person.Name, &person.Role, &person.ThumbPath, &person.ID, &person.IMDB, &ord); err != nil {
				rows.Close()
				return nil, err
			}
			title := out[key]
			switch kind {
			case "director":
				title.Directors = append(title.Directors, person)
			case "writer":
				title.Writers = append(title.Writers, person)
			case "crew":
				title.Crew = append(title.Crew, person)
			default:
				title.Cast = append(title.Cast, person)
			}
			out[key] = title
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}
