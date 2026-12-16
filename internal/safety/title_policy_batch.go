package safety

import (
	"context"
	"slices"
	"strings"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

type titlePolicyBatchKey struct{ service *Service }

type titlePolicyBatch struct {
	viewer *core.User
	tags   *titlePolicyTags
	movies labelDecisions
	tv     labelDecisions
}

type titlePolicyTags struct {
	source OwnerTagSource
	tags   map[core.RatingKey][]string
	known  map[core.RatingKey]bool
}

func (p *titlePolicyTags) OwnerTagsOf(key, showKey core.RatingKey) ([]string, bool) {
	if !p.known[key] || !p.known[showKey] {
		return p.source.OwnerTagsOf(key, showKey)
	}
	if p.tags == nil {
		return nil, false
	}
	return append(slices.Clone(p.tags[key]), p.tags[showKey]...), true
}

type labelFacts struct {
	key, parent core.RatingKey
	name        string
}

type labelDecisions struct {
	allowLabels, denyLabels []string
	known                   map[labelFacts]bool
}

func isTVLabel(t *core.Title) bool {
	return t.Type == core.TypeShow || t.Type == core.TypeSeason || t.Type == core.TypeEpisode
}

func (p titlePolicyBatch) shareLabel(t *core.Title, f compiledFilter) (bool, bool) {
	r := p.movies
	if isTVLabel(t) {
		r = p.tv
	}
	if !slices.Equal(r.allowLabels, f.allowLabels) || !slices.Equal(r.denyLabels, f.denyLabels) {
		return false, false
	}
	value, known := r.known[labelFacts{t.Key, t.ShowKey, t.CollectionName}]
	return value, known
}

// PrepareTitlePolicy batches owner tags and Plex share label predicates for
// the candidate window. Ratings, blocked genres and all other checks still
// use the original title facts and viewer policy.
func (s *Service) PrepareTitlePolicy(ctx context.Context, u *core.User, titles []core.Title) context.Context {
	if u == nil || s.ownerTags == nil || len(titles) == 0 {
		return ctx
	}
	batch := titlePolicyBatch{viewer: u}
	policy := s.ForUser(u)
	if len(policy.AllowedTags)+len(policy.ExcludedTags) != 0 {
		if reader, ok := s.ownerTags.(interface {
			OwnerTagsMany(context.Context, []core.RatingKey) (map[core.RatingKey][]string, error)
		}); ok {
			known := map[core.RatingKey]bool{0: true}
			var keys []core.RatingKey
			for _, t := range titles {
				for _, key := range [...]core.RatingKey{t.Key, t.ShowKey} {
					if !known[key] {
						known[key] = true
						keys = append(keys, key)
					}
				}
			}
			tags, err := reader.OwnerTagsMany(ctx, keys)
			if err != nil {
				tags = nil
			}
			batch.tags = &titlePolicyTags{s.ownerTags, tags, known}
		}
	}
	share := s.compiledFor(u)
	if len(share.movies.allowLabels)+len(share.movies.denyLabels)+len(share.tv.allowLabels)+len(share.tv.denyLabels) != 0 {
		var movies, tv []labelFacts
		for i := range titles {
			t := &titles[i]
			facts := labelFacts{t.Key, t.ShowKey, t.CollectionName}
			if isTVLabel(t) {
				tv = append(tv, facts)
			} else {
				movies = append(movies, facts)
			}
		}
		batch.movies = s.readLabelDecisions(ctx, share.movies, movies)
		batch.tv = s.readLabelDecisions(ctx, share.tv, tv)
	}
	return context.WithValue(ctx, titlePolicyBatchKey{s}, batch)
}

func (s *Service) readLabelDecisions(ctx context.Context, f compiledFilter, titles []labelFacts) labelDecisions {
	if len(titles) == 0 || len(f.allowLabels)+len(f.denyLabels) == 0 {
		return labelDecisions{}
	}
	result := labelDecisions{f.allowLabels, f.denyLabels, make(map[labelFacts]bool, len(titles))}
	predicate, predicateArgs := s.taggedLabelPredicate(f)
	for chunk := range store.Chunks(titles, 100) {
		err := func() error {
			args := make([]any, 0, 3*len(chunk)+len(predicateArgs))
			for _, facts := range chunk {
				args = append(args, facts.name, int64(facts.key), int64(facts.parent))
			}
			args = append(args, predicateArgs...)
			values := strings.TrimSuffix(strings.Repeat("(CAST(? AS TEXT),CAST(? AS BIGINT),CAST(? AS BIGINT)),", len(chunk)), ",")
			rows, err := s.db.QueryContext(ctx, "WITH facts(name,title_key,show_key) AS (VALUES "+values+") "+
				"SELECT name,title_key,show_key,"+predicate+" FROM facts", args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var facts labelFacts
				var passes bool
				if err := rows.Scan(&facts.name, &facts.key, &facts.parent, &passes); err != nil {
					return err
				}
				result.known[facts] = passes
			}
			return rows.Err()
		}()
		if err != nil {
			for _, facts := range chunk {
				result.known[facts] = false
			}
		}
	}
	return result
}
