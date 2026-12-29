package livetv

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
	"github.com/go-chi/chi/v5"
)

type tidyRow struct {
	ID       string `json:"id"`
	Number   string `json:"number"`
	Name     string `json:"name"`
	Group    string `json:"group"`
	SourceID string `json:"sourceId"`
	Logo     string `json:"logo,omitempty"`
	NextName string `json:"nextName"`
	NextLogo string `json:"nextLogo,omitempty"`
	Excluded bool   `json:"excluded,omitempty"`
	Related  bool   `json:"related,omitempty"`
	Hidden   bool   `json:"hidden,omitempty"`
}
type tidyResult struct {
	RevisedTotal int       `json:"revisedTotal,omitempty"`
	Revised      []tidyRow `json:"revised,omitempty"`
	Revision     string    `json:"revision"`
	Selected     int       `json:"selected"`
	Total        int       `json:"total"`
	Rows         []tidyRow `json:"rows"`
	Changed      int       `json:"changed"`
}

var errTidyGroupRemoved = errors.New("a selected group was removed during cleanup")

func (s *Service) tidyRoutes(r chi.Router) {
	r.Get("/tidy", func(w http.ResponseWriter, r *http.Request) {
		p, err := readTidyPolicy(r.Context(), s.o.DB)
		ownerResult(w, p, err)
	})
	handle := func(save bool) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			var req tidyRequest
			if !ownerBody(w, r, &req) {
				return
			}
			result, err := s.tidyChannels(r.Context(), req, save)
			if errors.Is(err, ErrChannelChanged) || errors.Is(err, errTidyGroupRemoved) {
				code, message := "channel_changed", "Channels changed. Preview again."
				if errors.Is(err, errTidyGroupRemoved) {
					code, message = "group_removed", "A selected group was removed during cleanup."
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusConflict)
				json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": code, "message": message}})
				return
			}
			ownerResult(w, result, err)
		}
	}
	r.Post("/tidy/preview", handle(false))
	r.Post("/tidy/apply", handle(true))
}

// Preserve earlier memberships and store only new exceptions. Repeating
// the same selection does not append another copy of its groups or IDs.
func (p tidyPolicy) excluding(ids []string, groups []tidyGroup, list []ChannelSummary, match, prior tidyMatcher) (tidyPolicy, error) {
	if len(ids) == 0 {
		return p, nil
	}
	x := tidyExceptions{Groups: groups, Prior: map[string][]tidyGroup{}}
	excluded := map[string]bool{}
	for _, id := range ids {
		excluded[id] = true
	}
	existing := map[string][]tidyGroup{}
	for _, batch := range p.Exceptions {
		if slices.Equal(batch.Groups, groups) {
			for _, id := range batch.IDs {
				existing[id] = batch.Prior[id]
			}
		}
	}
	for i := range list {
		c := &list[i]
		if !excluded[c.ID] || c.Kind != "iptv" || c.SourceID == "" || c.MergedInto != "" {
			continue
		}
		target := targetFromSummary(*c)
		if !match.matches(target) {
			continue
		}
		delete(excluded, c.ID)
		old := prior.memberships(target)
		if saved, ok := existing[c.ID]; ok && slices.Equal(saved, old) {
			continue
		}
		if len(old) > 0 {
			x.Prior[c.ID] = old
		}
		x.IDs = append(x.IDs, c.ID)
	}
	if len(excluded) > 0 {
		return p, ErrChannelChanged
	}
	if len(x.IDs) > 0 {
		p.Exceptions = append(slices.Clip(p.Exceptions), x)
	}
	return p, nil
}

func exclusionDigest(ids []string) string {
	h := sha256.New()
	if len(ids) > 0 {
		_ = json.NewEncoder(h).Encode(ids)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func tidyGeneration(ctx context.Context, q store.Querier) (int64, error) {
	var gen int64
	err := q.QueryRowContext(ctx, `SELECT generation FROM livetv_channel_epoch WHERE id=1`).Scan(&gen)
	return gen, err
}

// Compare what was actually reviewed. Changes to health, favourite state,
// import stamps and unrelated guide rows need not invalidate a preview.
func (s *Service) tidyChannels(ctx context.Context, r tidyRequest, save bool) (tidyResult, error) {
	if err := r.validate(); err != nil {
		return tidyResult{}, err
	}
	if (save || r.Offset > 0) && r.Revision == "" {
		return tidyResult{}, ErrChannelChanged
	}
	for attempt := 0; attempt < 3; attempt++ {
		result, retry, err := s.reviewLabels(ctx, r, save)
		if !retry {
			return result, err
		}
	}
	return tidyResult{}, ErrChannelChanged
}

func (s *Service) reviewLabels(ctx context.Context, r tidyRequest, save bool) (result tidyResult, retry bool, err error) {
	gen, err := tidyGeneration(ctx, s.o.DB)
	if err != nil {
		return result, false, err
	}
	if r.PreviousExclude != nil && save {
		return result, false, ErrChannelChanged
	}
	p, err := readTidyPolicy(ctx, s.o.DB)
	if err != nil {
		return result, false, err
	}
	list, err := s.channelSummaries(ctx)
	if err != nil {
		return result, false, err
	}
	selected := tidyScope{All: r.All, Groups: r.Groups}
	owners, err := s.tidyOwners(ctx, selected)
	if err != nil {
		return result, false, err
	}
	for _, g := range r.Groups {
		if g.OwnerGroupID != "" && owners[g.OwnerGroupID] == nil {
			return result, false, errTidyGroupRemoved
		}
	}
	match := compileTidyScope(selected, owners)
	// Keep the inputs common to every page and checkbox separate from the
	// chosen exclusions and the resulting names. Bind the rule being replaced
	// even when overlapping memberships leave every visible value unchanged.
	originalPolicy := ChannelRevision(p)
	base := sha256.New()
	inputs := json.NewEncoder(base)
	if err := inputs.Encode(originalPolicy); err != nil {
		return result, false, err
	}
	ids := map[string]bool{}
	for _, id := range r.ChannelIDs {
		ids[id] = true
	}
	var prior tidyMatcher
	if len(ids) > 0 || len(r.Exclude) > 0 || r.PreviousExclude != nil {
		active, err := s.compileTidy(ctx, p, nil, s.o.Now())
		if err != nil {
			return result, false, err
		}
		prior = active.clean
	}
	if len(ids) > 0 {
		if p.Keep == nil {
			p.Keep = map[string]bool{}
		}
		for id := range ids {
			delete(p.Allow, id)
			if r.Restore {
				p.Keep[id] = true
			} else {
				delete(p.Keep, id)
			}
		}
	}
	change := r
	if r.All && !r.Restore {
		groups, err := s.OwnerGroups(ctx)
		if err != nil {
			return result, false, err
		}
		seen := map[tidyGroup]bool{}
		var add []tidyGroup
		for _, g := range groups {
			add = append(add, tidyGroup{OwnerGroupID: g.ID})
		}
		for i := range list {
			c := &list[i]
			key := tidyGroup{SourceID: c.SourceID, Group: c.Group}
			if c.Kind == "iptv" && c.SourceID != "" && c.MergedInto == "" && !seen[key] {
				seen[key] = true
				add = append(add, key)
			}
		}
		change.All = false
		change.Groups = add
	}
	if (r.PreviousExclude != nil || len(r.Exclude) > 0 || len(r.Include) > 0) && (r.Restore || len(ids) > 0) {
		return result, false, ErrChannelChanged
	}
	p.change(change)
	includeMatch := match
	if r.All && len(p.Keep) > 0 && (len(r.Include) > 0 || len(r.PreviousInclude) > 0) {
		scope := tidyScope{Groups: change.Groups}
		expanded, err := s.tidyOwners(ctx, scope)
		if err != nil {
			return result, false, err
		}
		includeMatch = compileTidyScope(scope, expanded)
	}
	var before *previousProjection
	var oldPolicy tidyPolicy
	if r.PreviousExclude != nil {
		before = &previousProjection{groups: map[tidyGroup]bool{}}
		changedIDs := map[string]bool{}
		for _, id := range *r.PreviousExclude {
			changedIDs[id] = true
		}
		for _, id := range r.Exclude {
			changedIDs[id] = !changedIDs[id]
		}
		for _, id := range r.Include {
			changedIDs[id] = true
		}
		for _, id := range r.PreviousInclude {
			changedIDs[id] = true
		}
		for i := range list {
			if c := &list[i]; changedIDs[c.ID] {
				before.groups[tidyGroup{SourceID: c.SourceID, Group: c.Group}] = true
			}
		}
		oldPolicy, err = p.including(r.PreviousInclude, change.Groups, list, includeMatch)
		if err != nil {
			return result, false, err
		}
		oldPolicy, err = oldPolicy.excluding(*r.PreviousExclude, change.Groups, list, match, prior)
		if err != nil {
			return result, false, err
		}
	}
	p, err = p.including(r.Include, change.Groups, list, includeMatch)
	if err != nil {
		return result, false, err
	}
	p, err = p.excluding(r.Exclude, change.Groups, list, match, prior)
	if err != nil {
		return result, false, err
	}
	artBefore := s.reviewVersion.Load()
	var idx *channelLogoIndex
	if len(p.Clean.Groups) > 0 {
		idx = s.reviewLogoIndex(ctx)
	}
	oldHash := sha256.New()
	oldEnc := json.NewEncoder(oldHash)
	if before != nil {
		before.plan, err = s.compileTidy(ctx, oldPolicy, idx, s.o.Now())
		if err != nil {
			return result, false, err
		}
		if err := oldEnc.Encode(oldPolicy); err != nil {
			return result, false, err
		}
	}
	next, err := s.projectLabels(ctx, list, p, idx, before)
	if err != nil {
		return result, false, err
	}
	hash := sha256.New()
	enc := json.NewEncoder(hash)
	// Two previews can show the same names but preserve different exclusions.
	if err := enc.Encode(p); err != nil {
		return result, false, err
	}
	scope := change
	scope.Offset, scope.Limit, scope.Revision = 0, 0, ""
	scope.Exclude, scope.PreviousExclude = nil, nil
	scope.Include, scope.PreviousInclude, scope.RevisedOffset = nil, nil, 0
	if err := inputs.Encode(scope); err != nil {
		return result, false, err
	}
	if r.Limit == 0 {
		r.Limit = channelPageDefault
	}
	result.Rows = []tidyRow{}
	directCount := 0
	unchecked := map[string]bool{}
	for _, id := range r.Exclude {
		unchecked[id] = true
	}
	for _, id := range r.Include {
		if unchecked[id] {
			return result, false, ErrChannelChanged
		}
	}
	for i := range list {
		c := &list[i]
		if c.Kind != "iptv" || c.SourceID == "" || c.MergedInto != "" {
			continue
		}
		direct := ids[c.ID] || match.matches(targetFromSummary(*c))
		raw := rawSummary(*c)
		if ids[c.ID] {
			if _, covered := prior.decision(targetFromSummary(raw)); !covered {
				return result, false, ErrChannelChanged
			}
		}
		if direct {
			if err := inputs.Encode([]any{c.ID, c.Number, c.Name, c.Logo, c.Group, c.SourceID, raw.Name, raw.Logo, c.ownerLabel, c.customLogo, c.GuideID, c.GuideSourceID, c.Tidy}); err != nil {
				return result, false, err
			}
		}
		source := Channel{ID: c.ID, Name: raw.Name, Logo: raw.Logo}
		after := next.show(source)
		flags := tidyFlags(after)
		changed := c.Name != after.Name || c.Logo != after.Logo || (c.Tidy != nil && c.Tidy.Heading) != flags.Heading
		visible := direct || changed
		onPage := visible && result.Total >= r.Offset && len(result.Rows) < r.Limit
		if before != nil {
			old := after
			if before.groups[tidyGroup{SourceID: c.SourceID, Group: c.Group}] {
				old = before.labels.show(source)
			}
			heading := tidyFlags(old).Heading
			if direct || c.Name != old.Name || c.Logo != old.Logo || (c.Tidy != nil && c.Tidy.Heading) != heading {
				if err := oldEnc.Encode([]any{c.ID, c.Number, c.Name, c.Group, c.SourceID, c.Logo, old.Name, old.Logo, heading, direct}); err != nil {
					return result, false, err
				}
			}
			if !onPage && (old.Name != after.Name || old.Logo != after.Logo || heading != flags.Heading) {
				result.RevisedTotal++
				if result.RevisedTotal > r.RevisedOffset && len(result.Revised) < r.Limit {
					row := tidyRow{ID: c.ID, Number: c.Number, Name: old.Name, Group: c.Group, SourceID: c.SourceID, NextName: after.Name, Hidden: flags.Heading, Related: true}
					if old.Logo != "" {
						row.Logo = s.tidyLogoPath(c.ID, old.Logo)
					}
					if after.Logo != "" {
						row.NextLogo = s.tidyLogoPath(c.ID, after.Logo)
					}
					result.Revised = append(result.Revised, row)
				}
			}
		}
		if !visible {
			continue
		}
		result.Total++
		excluded := !r.Restore && len(ids) == 0 && (unchecked[c.ID] || flags.KeepOriginal)
		if direct {
			directCount++
			if !excluded {
				result.Selected++
			}
		}
		if changed {
			result.Changed++
		}
		if err := enc.Encode([]any{c.ID, c.Number, c.Name, c.Group, c.SourceID, c.Logo, after.Name, after.Logo, flags.Heading, direct}); err != nil {
			return result, false, err
		}
		if save || !onPage {
			continue
		}
		row := tidyRow{Excluded: excluded, Related: !direct, ID: c.ID, Number: c.Number, Name: c.Name, Group: c.Group, SourceID: c.SourceID, NextName: after.Name, Hidden: flags.Heading}
		if c.Logo != "" {
			row.Logo = "/ether/api/livetv/channels/" + url.PathEscape(c.ID) + "/logo"
		}
		if after.Logo == c.Logo {
			row.NextLogo = row.Logo
		} else if after.Logo != "" {
			row.NextLogo = s.tidyLogoPath(c.ID, after.Logo)
		}
		result.Rows = append(result.Rows, row)
	}
	if len(ids) > 0 && directCount != len(ids) || directCount == 0 && !r.Restore {
		return result, false, core.ErrNotFound
	}
	// Recheck the entire previous output. Only a toggled provider group
	// needed a second collision calculation.
	prefix := hex.EncodeToString(base.Sum(nil)) + "."
	result.Revision = prefix + exclusionDigest(r.Exclude) + "." + hex.EncodeToString(hash.Sum(nil))
	if r.PreviousExclude != nil {
		if r.Revision != prefix+exclusionDigest(*r.PreviousExclude)+"."+hex.EncodeToString(oldHash.Sum(nil)) {
			return result, false, ErrChannelChanged
		}
	} else if r.Revision != "" && result.Revision != r.Revision {
		return result, false, ErrChannelChanged
	}
	if !save || (result.Changed == 0 && ChannelRevision(p) == originalPolicy) {
		current, err := tidyGeneration(ctx, s.o.DB)
		if err != nil {
			return result, false, err
		}
		return result, current != gen, nil
	}
	data, err := json.Marshal(p)
	if err != nil {
		return result, false, err
	}
	retry, err = s.commitReview(ctx, gen, data, len(p.Clean.Groups) > 0, artBefore, idx, next)
	if !retry && err == nil {
		s.bumpLineup()
	}
	return result, retry, err
}

func (s *Service) commitReview(ctx context.Context, gen int64, data []byte, active bool, artBefore uint64, idx *channelLogoIndex, next *tidyLookup) (bool, error) {
	// An import that overtakes the review must win. Do not install an
	// older index after validating the proposed names.
	s.reviewLogoMu.Lock()
	defer s.reviewLogoMu.Unlock()
	if active && (s.reviewVersion.Load() != artBefore || idx != nil && (idx.request < s.logoPublished || !s.currentLogoConfig(idx))) {
		return true, nil
	}
	tx, err := s.beginOwnerGroupWrite(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	current, err := tidyGeneration(ctx, tx)
	if err != nil {
		return false, err
	}
	if gen != current {
		return true, nil
	}
	if !active {
		_, err = tx.ExecContext(ctx, "DELETE FROM livetv_cleanup_rules WHERE id=1")
	} else {
		_, err = tx.ExecContext(ctx, "INSERT INTO livetv_cleanup_rules(id,data) VALUES(1,?) ON CONFLICT(id) DO UPDATE SET data=excluded.data", string(data))
	}
	if err != nil {
		return false, err
	}
	if _, err = tx.ExecContext(ctx, "UPDATE livetv_channel_epoch SET generation=generation+1 WHERE id=1"); err != nil {
		return false, err
	}
	if err = tx.Commit(); err != nil {
		return false, err
	}
	s.lineupMu.Lock()
	if idx != nil {
		s.logoPublished = idx.request
	}
	s.tidyArt.Store(idx)
	if active {
		next.generation = gen + 1
		s.tidyIndex.Store(next)
	} else {
		s.tidyIndex.Store(nil)
	}
	s.lineupMu.Unlock()
	return false, nil

}

// A short-lived, channel-bound reference lets the existing owner logo proxy
// serve a proposed logo without disclosing the index URL or fetching it again.
func (s *Service) tidyLogoPath(id, logo string) string {
	if s.o.Sealer == nil {
		return ""
	}
	expiry := s.o.Now().Add(15 * time.Minute).Unix()
	raw, _ := json.Marshal(tidyLogo{URL: logo, Until: expiry})
	token, err := s.o.Sealer.SealField(string(raw), "livetv_tidy_logo", id)
	if err != nil {
		return ""
	}
	return "/ether/api/livetv/tidy/logo/" + url.PathEscape(id) + "?image=" + base64.RawURLEncoding.EncodeToString([]byte(token))
}

type tidyLogo struct {
	URL   string
	Until int64
}

func (s *Service) openTidyLogo(id, token string) string {
	if s.o.Sealer == nil || len(token) > 16384 {
		return ""
	}
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		return ""
	}
	plain, legacy, err := s.o.Sealer.OpenField(string(raw), "livetv_tidy_logo", id)
	if legacy || err != nil {
		return ""
	}
	var logo tidyLogo
	if json.Unmarshal([]byte(plain), &logo) != nil || logo.Until <= s.o.Now().Unix() || !validHTTP(logo.URL) {
		return ""
	}
	return logo.URL
}
